package harness

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"AgenticService/src/domain"
)

// 工具輸出在對話紀錄只存一份，完成紀錄以 message_id 指向它；事件的 message.start 也不重複內容。
func TestToolOutputIsStoredOnceSmoke(t *testing.T) {
	const marker = "只應出現一次的輸出"
	sessions := newMemorySessions(testSession())
	model := &scriptedModel{responses: []domain.ModelResponse{
		{ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "shell_exec", Arguments: map[string]any{"command": "build"}}}},
		{Content: "完成。"},
	}}
	tools := &fakeTools{
		definitions: []domain.ToolDefinition{{Name: "shell_exec"}},
		execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: marker, Details: map[string]any{"exit_code": 0}}, nil
		},
	}
	contains := func(value any) bool {
		encoded, err := json.Marshal(value)
		return err == nil && strings.Contains(string(encoded), marker)
	}
	events := map[string]int{}
	if _, err := newTestRunner(sessions, model, tools).Run(context.Background(), Input{Session: testSession(), UserInput: "建置"}, func(event domain.EngineEvent) error {
		if contains(event.Payload) {
			events[event.Type]++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var message *domain.Message
	var finished map[string]any
	copies := 0
	for _, entry := range sessions.entries {
		if contains(entry) {
			copies++
		}
		if entry.Message != nil && entry.Message.Role == "tool" {
			message = entry.Message
		}
		if entry.Type == domain.SessionEntryToolFinished {
			finished = entry.Data
		}
	}
	if copies != 1 || message == nil || message.Content != marker || message.Metadata["exit_code"] == nil {
		t.Fatalf("對話紀錄存了 %d 份：%+v", copies, message)
	}
	if finished["message_id"] != message.ID || finished["result_bytes"] != len(marker) || finished["is_error"] != false || finished["status"] == "" {
		t.Fatalf("完成紀錄無法對應到訊息：%+v", finished)
	}
	if events["message.start"] != 0 || events["message.end"] != 1 || events["tool.execution.end"] != 1 {
		t.Fatalf("事件中的輸出份數：%v", events)
	}
}
