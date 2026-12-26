package harness

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestSmokeRefusalSkipsToolParsingAndCompletionChallenge(t *testing.T) {
	for _, mode := range []ToolCallMode{ToolCallModeNative, ToolCallModeInstruction} {
		t.Run(string(mode), func(t *testing.T) {
			model := &scriptedModel{responses: []domain.ModelResponse{{StopReason: "refusal", Content: `{"tool_calls":[{"name":"shell_exec","arguments":{"command":"example"}}]}`, ToolCalls: []domain.ToolCall{{ID: "call_fake", Name: "shell_exec"}}}}}
			tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "shell_exec"}}, execute: func(context.Context, domain.Session, domain.ToolCall) (domain.ToolExecution, error) {
				t.Fatal("refusal executed tool")
				return domain.ToolExecution{}, nil
			}}
			runner := newTestRunner(newMemorySessions(testSession()), model, tools)
			runner.ToolCallMode = mode
			runner.MaxCompletionChecks = 2
			result, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "執行任務"}, nil)
			if err != nil || result.Message.StopReason != "refusal" || len(model.requests) != 1 {
				t.Fatalf("result=%+v calls=%d err=%v", result, len(model.requests), err)
			}
		})
	}
}

// 安全機制拒答時沒有正文，不可當成空回答重送，也不可讓 Run 以「沒有回答」失敗。
func TestRefusalWithoutTextIsExplainedOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal *domain.ModelRefusal
		want    string
	}{
		{"有說明", &domain.ModelRefusal{Category: "cyber", Explanation: "This request was declined."}, "供應商說明：This request was declined."},
		{"沒有說明", &domain.ModelRefusal{}, "安全機制拒絕"},
		{"其他供應商", nil, "安全機制拒絕"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedModel{responses: []domain.ModelResponse{{StopReason: "refusal", Refusal: tc.refusal}, {Content: "不應送出第二次"}}}
			runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{})
			result, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "提問"}, nil)
			if err != nil || len(model.requests) != 1 {
				t.Fatalf("requests=%d err=%v", len(model.requests), err)
			}
			if result.Message.StopReason != "refusal" || !strings.Contains(result.Message.Content, tc.want) || result.Message.Metadata["internal"] == true {
				t.Fatalf("message=%+v", result.Message)
			}
		})
	}
}

func TestSmokeContinuationSurvivesHarnessToolRound(t *testing.T) {
	state := &domain.ModelContinuation{Protocol: "responses", Scope: "synthetic-provider", Model: "test", Items: []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"synthetic"}`)}}
	model := &scriptedModel{responses: []domain.ModelResponse{
		{ToolCalls: []domain.ToolCall{{ID: "call_read", Name: "file_read"}}, Continuation: state},
		{Content: "已完成", Reasoning: "思考", Continuation: state},
	}}
	runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}})
	ended := 0
	result, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "讀取檔案"}, func(event domain.EngineEvent) error {
		message, ok := event.Payload["message"].(domain.Message)
		if ok && message.Continuation != nil {
			t.Errorf("%s 事件帶有續接狀態", event.Type)
		}
		if ok && event.Type == "message.end" && message.Role == "assistant" {
			ended++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 續接狀態只從對話紀錄讀取；思考內容仍要送到畫面。
	if ended != 2 || result.Message.Continuation != nil || result.Message.Reasoning != "思考" {
		t.Errorf("收到 %d 則回覆，結果為 %+v", ended, result.Message)
	}
	if len(model.requests) != 2 {
		t.Fatalf("turns=%d", len(model.requests))
	}
	for _, message := range model.requests[1].History {
		if message.Continuation == nil {
			continue
		}
		if message.Continuation == state || string(message.Continuation.Items[0]) != string(state.Items[0]) {
			t.Fatal("continuation lost or aliased")
		}
		return
	}
	t.Fatal("tool round history omitted encrypted reasoning")
}
