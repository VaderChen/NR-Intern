package filestore

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"AgenticService/src/domain"
	"AgenticService/src/ports"
)

// structuredResult 模擬 MCP 結構化結果：與正文重複，而且由大量小物件組成。
func structuredResult(rows int) map[string]any {
	items := make([]any, rows)
	for index := range items {
		items[index] = map[string]any{"order": fmt.Sprintf("WO-%05d", index), "status": "running", "quantity": float64(index), "site": "A1"}
	}
	return map[string]any{"structured_content": map[string]any{"items": items}, "execution_state": domain.ToolSucceeded, "phase": "tool_observation", "internal": true}
}

func historySession(tb testing.TB, results int) (*SessionRepository, string) {
	tb.Helper()
	repository, err := NewSessionRepository(tb.TempDir())
	if err != nil {
		tb.Fatal(err)
	}
	session, err := repository.Create(context.Background(), "agent-1", domain.CreateSessionInput{Title: "history"})
	if err != nil {
		tb.Fatal(err)
	}
	add := func(entries ...domain.SessionEntry) {
		if _, err := repository.AppendEntries(context.Background(), session.ID, entries); err != nil {
			tb.Fatal(err)
		}
	}
	add(domain.SessionEntry{Type: domain.SessionEntryOperationStarted, Data: map[string]any{"operation_id": "op"}},
		domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "u", Role: "user", Content: "提問", Metadata: map[string]any{"attachments": []any{map[string]any{"id": "a"}}}}})
	for index := range results {
		id := fmt.Sprint("call-", index)
		add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "a" + id, Role: "assistant", Content: "查詢", Reasoning: "不保存",
			ToolCalls: []domain.ToolCall{{ID: id, Name: "mcp__x__query", Arguments: map[string]any{"page": float64(index), "filter": map[string]any{"site": "A1"}}}},
			Usage:     &domain.Usage{InputTokens: 5}, Metadata: map[string]any{"internal": true, "phase": "tool_decision", "reason": "x"}}},
			domain.SessionEntry{Type: domain.SessionEntryToolDispatched, Data: map[string]any{"tool_call_id": id}})
		add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "t" + id, Role: "tool", ToolCallID: id, ToolName: "mcp__x__query", IsError: index == 1,
			Content: strings.Repeat("製令 WO running 數量 ", 150), Metadata: structuredResult(60)}},
			domain.SessionEntry{Type: domain.SessionEntryToolFinished, Data: map[string]any{"tool_call_id": id}})
	}
	add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "found", Role: "tool", ToolCallID: "f", ToolName: "find_tools", Content: "x", Metadata: map[string]any{"tools": []any{"a", "b"}, "count": float64(2)}}},
		domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "read", Role: "tool", ToolCallID: "r", ToolName: domain.ToolResultReadName, Content: "y", Metadata: map[string]any{"source_result_id": "t", "offset": float64(0)}}},
		domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "plain", Role: "assistant", Content: "完成"}},
		domain.SessionEntry{Type: domain.SessionEntryMessagesRetracted, Data: map[string]any{"from_message_id": "plain"}},
		domain.SessionEntry{Type: domain.SessionEntryCompaction, Data: map[string]any{"summary": "摘要", "through_sequence": float64(3)}})
	return repository, session.ID
}

// 只解碼需要的內容，必須與完整解碼後再篩選的結果相同；索引無法使用時也一樣。
func TestHistoryEntriesMatchFilteredEntries(t *testing.T) {
	repository, sessionID := historySession(t, 3)
	full, err := repository.ListEntries(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for after := range int64(len(full)) {
		var want []domain.SessionEntry
		for _, entry := range full[after:] {
			want = append(want, entry.ForHistory())
		}
		got, err := repository.ListEntriesAfter(context.Background(), sessionID, after)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("從序號 %d 之後讀取的結果不同", after)
		}
	}
	got, _ := repository.ListEntriesAfter(context.Background(), sessionID, 0)
	for _, entry := range got {
		if entry.Message != nil && entry.Message.Metadata["structured_content"] != nil {
			t.Fatal("保留了與正文重複的明細")
		}
	}
}

// 略過正文的紀錄只少了正文，其他欄位（呼叫編號、圖片、執行狀態）仍要能組出說明。
func TestOmittedContentIsNotDecoded(t *testing.T) {
	repository, sessionID := historySession(t, 3)
	if _, err := repository.AppendEntries(context.Background(), sessionID, []domain.SessionEntry{{Type: domain.SessionEntryMessage, Message: &domain.Message{
		ID: "image", Role: "tool", ToolCallID: "i", ToolName: "file_read", Content: "圖片內容", Images: []domain.ImageRef{{ID: "img", Width: 3}}}}}); err != nil {
		t.Fatal(err)
	}
	want, err := repository.ListEntriesAfter(context.Background(), sessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var omitted []int64
	for index, entry := range want {
		if entry.Message != nil && entry.Message.Role == "tool" && entry.Message.ID != "found" {
			message := *entry.Message
			message.Content, want[index].Message = "", &message
			omitted = append(omitted, entry.Sequence)
		}
	}
	got, err := repository.ListEntriesAfter(ports.WithOmittedContent(context.Background(), omitted), sessionID, 0)
	if err != nil || len(omitted) != 5 || !reflect.DeepEqual(got, want) {
		t.Fatalf("略過 %d 則正文後，其餘內容應相同：%v", len(omitted), err)
	}
}

func BenchmarkHistoryEntries(b *testing.B) {
	repository, sessionID := historySession(b, 60)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := repository.ListEntriesAfter(context.Background(), sessionID, 0); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFullEntries(b *testing.B) {
	repository, sessionID := historySession(b, 60)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := repository.ListEntriesPage(context.Background(), sessionID, 0, 0); err != nil {
			b.Fatal(err)
		}
	}
}
