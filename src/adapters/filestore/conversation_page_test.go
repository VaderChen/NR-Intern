package filestore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"AgenticService/src/domain"
)

// conversationSession 建立含工具結果、撤回與超過讀取緩衝區長行的對話。
func conversationSession(t *testing.T) (*SessionRepository, string) {
	t.Helper()
	repository, err := NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := repository.Create(context.Background(), "agent-1", domain.CreateSessionInput{Title: "conversation"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(entryType string, message *domain.Message, data map[string]any) {
		if _, err := repository.AppendEntry(context.Background(), session.ID, domain.SessionEntry{Type: entryType, Message: message, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	for index := range 6 {
		operation := map[string]any{"operation_id": fmt.Sprint("op", index)}
		add(domain.SessionEntryOperationStarted, nil, operation)
		add(domain.SessionEntryMessage, &domain.Message{ID: fmt.Sprint("u", index), Role: "user", Content: fmt.Sprint("提問 ", index)}, nil)
		add(domain.SessionEntryMessage, &domain.Message{ID: fmt.Sprint("a", index), Role: "assistant", Content: "處理中",
			ToolCalls: []domain.ToolCall{{ID: "call", Name: "file_write", Arguments: map[string]any{"content": strings.Repeat("參", 5000)}}}}, nil)
		for call := range 8 {
			// 每行長度不同且超過 64 KiB，確認沿用緩衝區時內容不會互相覆蓋。
			body := strings.Repeat(string(rune('a'+(index*8+call)%26)), 70<<10+index*911+call*37)
			metadata := map[string]any{"path": "x"}
			if call == 3 {
				metadata["produced_paths"] = []any{fmt.Sprint("/tmp/", index)}
			}
			add(domain.SessionEntryMessage, &domain.Message{ID: fmt.Sprint("t", index, "-", call), Role: "tool", ToolCallID: "call", Content: body, IsError: index == 2, Metadata: metadata}, nil)
			add(domain.SessionEntryToolFinished, nil, map[string]any{"output": body})
		}
		add(domain.SessionEntryOperationFinished, nil, operation)
	}
	add(domain.SessionEntryMessagesRetracted, nil, map[string]any{"from_message_id": "u5"})
	return repository, session.ID
}

func TestConversationPageMatchesFilteredEntries(t *testing.T) {
	repository, sessionID := conversationSession(t)
	ctx := context.Background()
	full, err := repository.ListEntries(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.ConversationEntries(full)
	for _, limit := range []int{1, 5, 7, 1000} {
		got, after, emptyPages := []domain.SessionEntry{}, int64(0), 0
		for {
			page, last, more, err := repository.ListConversationPage(ctx, sessionID, after, limit)
			if err != nil {
				t.Fatal(err)
			}
			if more && last <= after {
				t.Fatalf("limit %d：分頁位置停在 %d", limit, after)
			}
			if len(page) == 0 {
				emptyPages++
			}
			got, after = append(got, page...), last
			if !more {
				break
			}
		}
		if after != full[len(full)-1].Sequence {
			t.Fatalf("limit %d：最後位置 %d", limit, after)
		}
		if limit == 1 && emptyPages == 0 {
			t.Fatal("測試資料必須包含整頁都被略過的情況")
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("limit %d：分頁結果與完整紀錄篩選後不同（%d / %d）", limit, len(got), len(want))
		}
	}
	size := 0
	for _, entry := range want {
		if entry.Message != nil {
			size += len(entry.Message.Content)
			if entry.Message.Role == "tool" && (entry.Message.Content != "" || entry.Message.Metadata["produced_paths"] == nil) {
				t.Fatalf("工具結果只應保留產出檔案：%#v", entry.Message.Metadata)
			}
		}
	}
	if size > 1000 {
		t.Fatalf("畫面內容仍帶有 %d 位元組", size)
	}
}

func TestConversationPageFallsBackWhenSequencesAreUnsorted(t *testing.T) {
	repository, sessionID := conversationSession(t)
	directory, err := repository.sessionDir(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(directory, sessionEntriesFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(`{"id":"late","session_id":"` + sessionID + `","sequence":1,"type":"turn_started","created_at":"2026-01-01T00:00:00Z"}` + "\n")
	if err = errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	full, err := repository.ListEntries(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	got, _, more, err := repository.ListConversationPage(context.Background(), sessionID, 0, 0)
	if err != nil || more {
		t.Fatal(err, more)
	}
	if want := domain.ConversationEntries(full); !reflect.DeepEqual(got, want) {
		t.Fatalf("退回掃描時結果不同（%d / %d）", len(got), len(want))
	}
}

func TestListMessagesKeepsLongLinesIntact(t *testing.T) {
	repository, sessionID := conversationSession(t)
	entries, err := repository.ListEntries(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.Message{}
	for _, entry := range entries {
		if entry.Message != nil {
			if entry.Message.ID == "u5" {
				break // 撤回紀錄移除 u5 與其後的內容
			}
			want = append(want, *entry.Message)
		}
	}
	got, err := repository.ListMessages(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("訊息內容不同（%d / %d）", len(got), len(want))
	}
	for _, message := range got {
		if message.Role == "tool" && strings.Trim(message.Content, message.Content[:1]) != "" {
			t.Fatalf("%s 的內容混入其他行", message.ID)
		}
	}
}
