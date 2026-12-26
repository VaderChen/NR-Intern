package domain

import (
	"reflect"
	"testing"
)

func TestForConversationKeepsOnlyDisplayedContent(t *testing.T) {
	tool := func(isError bool, metadata map[string]any) SessionEntry {
		return SessionEntry{Type: SessionEntryMessage, Message: &Message{Role: "tool", Content: "全文", IsError: isError, Metadata: metadata}}
	}
	for name, entry := range map[string]SessionEntry{
		"工具執行紀錄":  {Type: SessionEntryToolFinished},
		"壓縮紀錄":    {Type: SessionEntryCompaction},
		"沒有訊息":    {Type: SessionEntryMessage},
		"沒有產出檔案":  tool(false, map[string]any{"path": "x"}),
		"失敗的工具結果": tool(true, map[string]any{"produced_paths": []any{"/a"}}),
	} {
		if value, ok := entry.ForConversation(); ok {
			t.Errorf("%s 不應保留：%#v", name, value)
		}
	}
	produced := tool(false, map[string]any{"produced_paths": []any{"/a"}, "diff": "很長"})
	value, ok := produced.ForConversation()
	if !ok || value.Message.Content != "" || !reflect.DeepEqual(value.Message.Metadata, map[string]any{"produced_paths": []any{"/a"}}) {
		t.Fatalf("產出檔案紀錄不正確：%#v", value.Message)
	}
	if produced.Message.Content != "全文" || len(produced.Message.Metadata) != 2 {
		t.Fatal("不得改動原本的紀錄")
	}
	assistant := SessionEntry{Type: SessionEntryMessage, Message: &Message{Role: "assistant", Content: "回答", Continuation: &ModelContinuation{},
		Usage: &Usage{InputTokens: 3}, ToolCalls: []ToolCall{{ID: "1", Name: "file_write", Arguments: map[string]any{"content": "很長"}}}}}
	value, ok = assistant.ForConversation()
	if !ok || value.Message.Content != "回答" || value.Message.Usage == nil || value.Message.Continuation != nil {
		t.Fatalf("回答內容不正確：%#v", value.Message)
	}
	if !reflect.DeepEqual(value.Message.ToolCalls, []ToolCall{{ID: "1", Name: "file_write"}}) || assistant.Message.ToolCalls[0].Arguments == nil {
		t.Fatalf("工具呼叫不正確：%#v", value.Message.ToolCalls)
	}
}
