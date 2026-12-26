package results

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

type fakeMessages struct {
	sessions map[string][]domain.Message
	full     int
}

func (f *fakeMessages) ListMessages(_ context.Context, id string) ([]domain.Message, error) {
	f.full++
	return f.sessions[id], nil
}

func (f *fakeMessages) ListRecentMessages(_ context.Context, id string, limit int) ([]domain.Message, error) {
	values := f.sessions[id]
	return values[max(0, len(values)-limit):], nil
}

func toolMessage(id, callID, content string) domain.Message {
	return domain.Message{ID: id, Role: "tool", ToolCallID: callID, ToolName: "shell_exec", Content: content}
}

func read(t *testing.T, source ports.MessageReader, arguments map[string]any) domain.ToolExecution {
	t.Helper()
	result, err := NewReadTool(source).Execute(context.Background(), tools.Invocation{
		Session: domain.Session{ID: "s1"},
		Call:    domain.ToolCall{ID: "c", Name: domain.ToolResultReadName, Arguments: arguments},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// 依 next_offset 一路讀到結尾，拼回來必須逐字等於原文，中文也不能從字元中間切開。
func TestPagesRebuildTheOriginalResult(t *testing.T) {
	var original strings.Builder
	for index := range 900 {
		fmt.Fprintf(&original, "第 %d 筆：製令狀態 running🚀\n", index)
	}
	source := &fakeMessages{sessions: map[string][]domain.Message{"s1": {toolMessage("msg_1", "call_1", original.String())}}}
	var rebuilt strings.Builder
	offset, total := 0, utf8.RuneCountInString(original.String())
	for range 100 {
		result := read(t, source, map[string]any{"result_id": "msg_1", "offset": offset, "limit": 997})
		if result.IsError {
			t.Fatal(result.Content)
		}
		page, note, found := cutLast(result.Content, "\n[")
		if !found || !strings.Contains(note, fmt.Sprintf("共 %d 字", total)) {
			t.Fatalf("missing position note: %q", result.Content[max(0, len(result.Content)-120):])
		}
		rebuilt.WriteString(page)
		offset = result.Details["next_offset"].(int)
		if offset == total {
			if !strings.Contains(note, "已到結尾") {
				t.Fatalf("last page does not say so: %q", note)
			}
			break
		}
		if !strings.Contains(note, fmt.Sprintf("offset=%d", offset)) {
			t.Fatalf("note does not give the next offset %d: %q", offset, note)
		}
	}
	if rebuilt.String() != original.String() {
		t.Fatalf("pages rebuilt %d bytes, want %d identical bytes", rebuilt.Len(), original.Len())
	}
}

func cutLast(value, separator string) (string, string, bool) {
	index := strings.LastIndex(value, separator)
	if index < 0 {
		return value, "", false
	}
	return value[:index], value[index:], true
}

func TestQueryFindsEveryHitWithUsableOffsets(t *testing.T) {
	filler := strings.Repeat("無關內容 ", 200)
	content := filler + "目標 WO-7731 進行中" + filler + "又一次 wo-7731 完成" + filler
	source := &fakeMessages{sessions: map[string][]domain.Message{"s1": {toolMessage("msg_1", "call_1", content)}}}
	result := read(t, source, map[string]any{"result_id": "msg_1", "query": "WO-7731"})
	if result.Details["matched"] != 2 || !strings.Contains(result.Content, "進行中") || !strings.Contains(result.Content, "完成") {
		t.Fatalf("query result = %v %q", result.Details, result.Content)
	}
	first := strings.Index(content, "WO-7731")
	want := fmt.Sprintf("[第 %d 字]", utf8.RuneCountInString(content[:first]))
	if !strings.Contains(result.Content, want) {
		t.Fatalf("missing %s in %q", want, result.Content)
	}
	if none := read(t, source, map[string]any{"result_id": "msg_1", "query": "不存在的字"}); none.IsError || none.Details["matched"] != 0 {
		t.Fatalf("no-match result = %+v", none)
	}
}

// 命中太多時必須分批，而且照著提示續找能走完全部，不漏也不會停在原地。
func TestQueryContinuesPastTheMatchLimit(t *testing.T) {
	const hits = 57
	content := strings.Repeat("ERR"+strings.Repeat("x", 400), hits)
	source := &fakeMessages{sessions: map[string][]domain.Message{"s1": {toolMessage("msg_1", "call_1", content)}}}
	offset, seen := 0, 0
	for range hits {
		result := read(t, source, map[string]any{"result_id": "msg_1", "query": "err", "offset": offset})
		seen += result.Details["matched"].(int)
		_, rest, more := strings.Cut(result.Content, "續找用 offset=")
		if !more {
			break
		}
		previous := offset
		if _, err := fmt.Sscanf(rest, "%d]", &offset); err != nil || offset <= previous {
			t.Fatalf("continuation offset %d does not move past %d (%v)", offset, previous, err)
		}
	}
	if seen != hits {
		t.Fatalf("walked %d hits, want %d", seen, hits)
	}
}

func TestOnlyTheCurrentConversationIsReadable(t *testing.T) {
	source := &fakeMessages{sessions: map[string][]domain.Message{
		"s1": {{ID: "msg_user", Role: "user", Content: "提問"}},
		"s2": {toolMessage("msg_secret", "call_1", "另一個對話的資料")},
	}}
	for _, id := range []string{"msg_secret", "call_1", "msg_user", ""} {
		result := read(t, source, map[string]any{"result_id": id})
		if !result.IsError || strings.Contains(result.Content, "另一個對話的資料") {
			t.Fatalf("result_id %q returned %q", id, result.Content)
		}
	}
}

func TestOldResultsFallBackToTheWholeTranscript(t *testing.T) {
	messages := []domain.Message{toolMessage("msg_old", "call_old", "很久以前的結果")}
	for index := range recentMessages + 5 {
		messages = append(messages, toolMessage(fmt.Sprintf("msg_%d", index), "call_repeat", fmt.Sprint(index)))
	}
	source := &fakeMessages{sessions: map[string][]domain.Message{"s1": messages}}
	if result := read(t, source, map[string]any{"result_id": "call_repeat"}); !strings.HasPrefix(result.Content, fmt.Sprint(recentMessages+4)) || source.full != 0 {
		t.Fatalf("recent lookup = %q after %d full reads", result.Content, source.full)
	}
	if result := read(t, source, map[string]any{"result_id": "msg_old"}); !strings.HasPrefix(result.Content, "很久以前的結果") || source.full != 1 {
		t.Fatalf("old lookup = %q after %d full reads", result.Content, source.full)
	}
	if result := read(t, source, map[string]any{"result_id": "msg_old", "offset": 999}); !result.IsError {
		t.Fatalf("offset past the end = %+v", result)
	}
}

// 子任務的紀錄不在對話儲存中；有指定時只查指定的那一份。
func TestReadsTheTranscriptGivenByTheContext(t *testing.T) {
	stored := &fakeMessages{sessions: map[string][]domain.Message{"s1": {toolMessage("msg_1", "call_1", "主要對話的結果")}}}
	own := &fakeMessages{sessions: map[string][]domain.Message{"s1": {toolMessage("msg_2", "call_2", "子任務的結果")}}}
	for id, want := range map[string]bool{"msg_1": false, "msg_2": true} {
		result, err := NewReadTool(stored).Execute(ports.WithTranscript(context.Background(), own), tools.Invocation{
			Session: domain.Session{ID: "s1"}, Call: domain.ToolCall{ID: "c", Name: domain.ToolResultReadName, Arguments: map[string]any{"result_id": id}},
		}, nil)
		if err != nil || result.IsError == want || want && !strings.Contains(result.Content, "子任務的結果") {
			t.Errorf("%s：%+v %v", id, result, err)
		}
	}
}
