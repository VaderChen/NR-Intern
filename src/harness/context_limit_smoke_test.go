package harness

import (
	"AgenticService/src/adapters/openaicompat"
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"strings"
	"testing"
)

func contextRejection() error {
	return &openaicompat.ProviderError{StatusCode: 400, Message: "request (8982 tokens) exceeds the available context size (8192 tokens), try increasing it"}
}

func TestSmokeContextLimitRecoveryPreservesTaskAndToolExecution(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	model := &scriptedModel{errors: []error{contextRejection()}, responses: []domain.ModelResponse{
		{}, {ToolCalls: []domain.ToolCall{{ID: "write_once", Name: "file_write", Arguments: map[string]any{"content": "<html>game</html>"}}}}, {Content: "建立完成"},
	}}
	calls := 0
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_write"}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		calls++
		return domain.ToolExecution{ToolCallID: call.ID, Content: "written"}, nil
	}}
	runner := newTestRunner(sessions, model, tools)
	runner.ToolCallMode = ToolCallModeNative
	runner.SystemPrompt = "不可變更權限或讀取金鑰"
	result, err := runner.Run(context.Background(), Input{Session: session, UserInput: "建立五子棋 HTML"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(model.requests) != 3 || result.Message.Content != "建立完成" {
		t.Fatalf("calls=%d requests=%d result=%+v", calls, len(model.requests), result)
	}
	first, next := model.requests[0], model.requests[1]
	if first.SystemPrompt != next.SystemPrompt || first.UserPrompt != next.UserPrompt || first.ToolPrompt != next.ToolPrompt || len(next.Tools) != 1 {
		t.Fatal("復原遺失任務約束或工具契約")
	}
	if len(next.PhasePrompt) >= len(first.PhasePrompt) || !strings.Contains(next.PhasePrompt, "不跳脫 HTML") {
		t.Fatal("精簡提示未縮小或遺失 HTML 原始碼規則")
	}
}

func TestSmokeContextLimitRecoveryIsBounded(t *testing.T) {
	model := &scriptedModel{errors: []error{contextRejection(), contextRejection()}}
	runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{})
	_, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "hello"}, nil)
	if err == nil || len(model.requests) != 2 {
		t.Fatalf("err=%v requests=%d", err, len(model.requests))
	}
}

type contextErrorAfterOutput struct{ calls int }

func (m *contextErrorAfterOutput) Stream(_ context.Context, _ domain.ModelRequest, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	m.calls++
	if err := sink(domain.ModelEvent{Type: domain.ModelEventTextDelta, Delta: "部分回覆"}); err != nil {
		return domain.ModelResponse{}, err
	}
	return domain.ModelResponse{}, contextRejection()
}
func TestSmokeContextLimitDoesNotRetryAfterOutput(t *testing.T) {
	model := &contextErrorAfterOutput{}
	sessions := newMemorySessions(testSession())
	runner := newTestRunner(sessions, &scriptedModel{}, &fakeTools{})
	runner.Model = model
	runner.Context.Model = model
	_, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "hello"}, nil)
	if err == nil || model.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, model.calls)
	}
}

func TestSmokeSmallContextDefaultReservation(t *testing.T) {
	manager := &ContextManager{Capabilities: &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 8192}}}
	if got := manager.budget(normalizeContextConfig(ContextConfig{}), testSession()); got != 6144 {
		t.Fatalf("budget=%d", got)
	}
}
