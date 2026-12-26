package harness

import (
	"AgenticService/src/domain"
	"context"
	"strings"
	"testing"
)

func TestSmokeIncompleteToolBatchRecoversOnce(t *testing.T) {
	for _, reason := range []string{"length", "tool_arguments_incomplete"} {
		t.Run(reason, func(t *testing.T) {
			model := &scriptedModel{responses: []domain.ModelResponse{
				{StopReason: reason, ToolCalls: []domain.ToolCall{{ID: "discard", Name: "file_write"}}},
				{ToolCalls: []domain.ToolCall{{ID: "complete", Name: "file_write", Arguments: map[string]any{"path": "gomoku.html", "content": "<html>game</html>"}}}},
				{Content: "完成"},
			}}
			calls := 0
			tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_write"}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
				calls++
				if call.ID != "complete" {
					t.Fatalf("不完整批次被執行：%s", call.ID)
				}
				return domain.ToolExecution{ToolCallID: call.ID, Content: "written"}, nil
			}}
			runner := newTestRunner(newMemorySessions(testSession()), model, tools)
			runner.ToolCallMode = ToolCallModeNative
			result, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "建立五子棋 HTML"}, nil)
			if err != nil || calls != 1 || result.Message.Content != "完成" || len(model.requests) != 3 {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, calls)
			}
			if !strings.Contains(steeringText(model.requests[1]), "不可續接半截 JSON") {
				t.Fatal("缺少重新產生較小操作指示")
			}
		})
	}
}

func TestSmokeIncompleteToolBatchStopsAfterOneRecovery(t *testing.T) {
	model := &scriptedModel{responses: []domain.ModelResponse{{StopReason: "tool_arguments_incomplete"}}}
	runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{})
	_, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "建立 HTML"}, nil)
	if err == nil || len(model.requests) != 2 || !strings.Contains(err.Error(), "本輪工具未執行") {
		t.Fatalf("err=%v requests=%d", err, len(model.requests))
	}
}
