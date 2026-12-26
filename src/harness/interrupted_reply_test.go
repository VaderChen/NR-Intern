package harness

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"AgenticService/src/domain"
	"AgenticService/src/ports"
)

type providerFailure struct{ temporary bool }

func (e providerFailure) Error() string                  { return "stream interrupted" }
func (e providerFailure) TemporaryProviderFailure() bool { return e.temporary }

// interruptedModel 在指定的請求先輸出片段，再以錯誤結束。
type interruptedModel struct {
	scriptedModel
	events map[int][]domain.ModelEvent
}

func (m *interruptedModel) Stream(ctx context.Context, request domain.ModelRequest, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	response, err := m.scriptedModel.Stream(ctx, request, sink)
	for _, event := range m.events[len(m.requests)-1] {
		if sinkErr := sink(event); sinkErr != nil {
			return domain.ModelResponse{}, sinkErr
		}
	}
	return response, err
}

// 輸出途中斷線時重新要求同一輪：請求內容不變、工具不會重複執行，片段不寫入對話。
func TestInterruptedReplyIsAskedAgain(t *testing.T) {
	text := []domain.ModelEvent{{Type: domain.ModelEventTextDelta, Delta: "寫到一半的回答"}}
	call := []domain.ModelEvent{{Type: domain.ModelEventToolCallDelta, Delta: `{"path":`, ToolCall: &domain.ToolCallDelta{ID: "half", Name: "lookup"}}}
	lookup := domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: "call-1", Name: "lookup", Arguments: map[string]any{"path": "a"}}}, Usage: domain.Usage{InputTokens: 900}}
	answer, down, fatal := domain.ModelResponse{Content: "查詢完成。"}, providerFailure{temporary: true}, providerFailure{}
	for _, test := range []struct {
		name      string
		errors    []error
		responses []domain.ModelResponse
		events    map[int][]domain.ModelEvent
		requests  int
		tools     int
		failed    bool
	}{
		{"工具參數寫到一半", []error{down}, []domain.ModelResponse{{}, lookup, answer}, map[int][]domain.ModelEvent{0: call}, 3, 1, false},
		{"回答寫到一半", []error{nil, down}, []domain.ModelResponse{lookup, {}, answer}, map[int][]domain.ModelEvent{1: text}, 3, 1, false},
		{"完成一輪後重新計算次數", []error{down, down, nil, down, down}, []domain.ModelResponse{{}, {}, lookup, {}, {}, answer}, map[int][]domain.ModelEvent{0: text, 1: text, 3: text, 4: text}, 6, 1, false},
		{"連續三次都中斷", []error{down, down, down}, []domain.ModelResponse{{}, {}, {}, answer}, map[int][]domain.ModelEvent{0: text, 1: text, 2: text}, 3, 0, true},
		{"永久性錯誤", []error{fatal}, []domain.ModelResponse{{}, answer}, map[int][]domain.ModelEvent{0: text}, 1, 0, true},
		{"沒有輸出就失敗由轉接層重試", []error{down}, []domain.ModelResponse{{}, answer}, nil, 1, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				session := testSession()
				sessions := newMemorySessions(session)
				model := &interruptedModel{scriptedModel: scriptedModel{errors: test.errors, responses: test.responses}, events: test.events}
				executed := 0
				runtime := &fakeTools{definitions: []domain.ToolDefinition{{Name: "lookup", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
					executed++
					return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "結果"}, nil
				}}
				discarded := 0
				runner := newTestRunner(sessions, &model.scriptedModel, runtime)
				runner.Model, runner.Budget.MaxTurns = model, 8
				result, err := runner.Run(context.Background(), Input{Session: session, UserInput: "查詢"}, func(event domain.EngineEvent) error {
					message, _ := event.Payload["message"].(map[string]any)
					metadata, _ := message["metadata"].(map[string]any)
					if event.Type == "message.end" && metadata["phase"] == "reply_interrupted" && metadata["internal"] == true {
						discarded++
					}
					return nil
				})
				if (err != nil) != test.failed || len(model.requests) != test.requests || executed != test.tools {
					t.Fatalf("err=%v，請求 %d，執行工具 %d 次", err, len(model.requests), executed)
				}
				interruptions := 0
				for index, failure := range test.errors {
					if failure == nil || index+1 >= len(model.requests) {
						continue
					}
					interruptions++
					left, right := model.requests[index], model.requests[index+1]
					samePrefix(t, "重新要求", left, right)
					if !reflect.DeepEqual(left.History, right.History) || left.UserPrompt != right.UserPrompt {
						t.Fatalf("重新要求時歷史改變：\n%+v\n%+v", left.History, right.History)
					}
				}
				if discarded != interruptions {
					t.Fatalf("作廢 %d 則片段，預期 %d", discarded, interruptions)
				}
				if !test.failed && result.Message.Content != answer.Content {
					t.Fatalf("回答 = %q", result.Message.Content)
				}
				messages, _ := sessions.ListMessages(context.Background(), session.ID)
				for _, message := range messages {
					if strings.Contains(message.Content, "寫到一半") {
						t.Fatal("中斷的片段寫進了對話")
					}
				}
			})
		})
	}
}

// 等待重新要求時取消，要立即以取消結束，不再送出請求。
func TestInterruptedReplyStopsWhenCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		session := testSession()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		model := &interruptedModel{scriptedModel: scriptedModel{errors: []error{providerFailure{temporary: true}}, responses: []domain.ModelResponse{{}, {Content: "不應出現"}}},
			events: map[int][]domain.ModelEvent{0: {{Type: domain.ModelEventTextDelta, Delta: "片段"}}}}
		runner := newTestRunner(newMemorySessions(session), &model.scriptedModel, &fakeTools{})
		runner.Model = model
		started := time.Now()
		_, err := runner.Run(ctx, Input{Session: session, UserInput: "查詢"}, func(event domain.EngineEvent) error {
			if event.Type == "turn.end" {
				cancel()
			}
			return nil
		})
		if waited := time.Since(started); !errors.Is(err, domain.ErrCanceled) || len(model.requests) != 1 || waited != 0 {
			t.Fatalf("err=%v，請求 %d，取消後又等了 %v", err, len(model.requests), waited)
		}
	})
}
