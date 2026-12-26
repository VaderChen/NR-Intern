package openaicompat

import (
	"AgenticService/src/domain"
	"testing"
)

func TestSmokeChatAssistantHistoryNormalization(t *testing.T) {
	m := &Model{}
	messages := m.messages(domain.ModelRequest{History: []domain.Message{
		{Role: "user", Content: "HELLO"},
		{Role: "assistant", Content: "你好"},
		{Role: "assistant", Reasoning: "僅思考"},
		{Role: "assistant", Content: "請告訴我需求"},
	}}, nil)
	if len(messages) != 2 || messages[1].Content != "你好\n\n請告訴我需求" {
		t.Fatalf("messages = %+v", messages)
	}
}

func TestSmokeChatAssistantHistoryPreservesToolBoundaries(t *testing.T) {
	m := &Model{}
	messages := m.messages(domain.ModelRequest{History: []domain.Message{
		{Role: "assistant", Content: "查詢中"},
		{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: "call_a", Name: "lookup"}}},
		{Role: "tool", ToolCallID: "call_a", Content: "結果"},
		{Role: "assistant", Content: "完成"},
		{Role: "user", Content: "再確認"},
		{Role: "assistant", Content: "已確認"},
	}}, nil)
	if len(messages) != 6 || len(messages[1].ToolCalls) != 1 || messages[2].ToolCallID != "call_a" {
		t.Fatalf("messages = %+v", messages)
	}
}

func TestSmokeChatAssistantHistoryPreservesContinuation(t *testing.T) {
	m := &Model{}
	continuation := &domain.ModelContinuation{}
	messages := m.messages(domain.ModelRequest{History: []domain.Message{
		{Role: "assistant", Content: "第一段"},
		{Role: "assistant", Continuation: continuation},
		{Role: "assistant", Content: "第二段"},
	}}, nil)
	if len(messages) != 3 || messages[1].Continuation != continuation {
		t.Fatalf("continuation 邊界遺失：%+v", messages)
	}
}
