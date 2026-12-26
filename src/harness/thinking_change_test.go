package harness

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"testing"
)

// 上游支援時，切換思考程度只追加註記：請求層級的設定、固定指示與先前的歷史都不變，重新啟動後也一樣。
// 不支援、回到模型預設，或從關閉改為開啟時，改用新的請求層級設定，不留下切換點。
func TestThinkingChangeKeepsThePromptPrefix(t *testing.T) {
	type step struct{ mode, base, marks string }
	for _, test := range []struct {
		name      string
		supported bool
		steps     []step
	}{
		{"supported", true, []step{{"medium", "medium", ""}, {"high", "medium", "high"}, {"high", "medium", "high"}, {"medium", "medium", "high,medium"}, {"none", "medium", "high,medium,none"}}},
		{"unsupported", false, []step{{"medium", "medium", ""}, {"high", "high", ""}}},
		{"back_to_default", true, []step{{"", "", ""}, {"high", "", "high"}, {"", "", ""}}},
		{"from_disabled", true, []step{{"none", "none", ""}, {"high", "high", ""}, {"none", "high", "none"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := &scriptedModel{responses: []domain.ModelResponse{{Content: "完成。"}}}
			sessions := newMemorySessions(testSession())
			start := func() *Runner {
				runner := newTestRunner(sessions, model, &fakeTools{})
				runner.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 200_000, ThinkingChanges: test.supported}}
				return runner
			}
			runner := start()
			var before domain.ModelRequest
			for index, step := range test.steps {
				if index == 2 {
					runner = start() // 重新啟動後由保存的狀態接續。
				}
				if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", index), Session: testSession(), UserInput: fmt.Sprintf("第 %d 題", index), ThinkingMode: step.mode}, nil); err != nil {
					t.Fatal(err)
				}
				request := model.lastRequest()
				marks := ""
				for _, message := range request.History {
					if mode, ok := message.Metadata[domain.MessageThinkingMode].(string); ok {
						if marks != "" {
							marks += ","
						}
						marks += mode
					}
				}
				if request.ThinkingMode != step.mode || request.BaseThinkingMode != step.base || marks != step.marks {
					t.Fatalf("第 %d 題：程度 %q、基準 %q、切換點 %q，預期 %+v", index, request.ThinkingMode, request.BaseThinkingMode, marks, step)
				}
				if index > 0 && test.name == "supported" {
					if request.SystemPrompt != before.SystemPrompt || request.PhasePrompt != before.PhasePrompt || request.ContextPrompt != before.ContextPrompt {
						t.Errorf("第 %d 題改變了固定指示", index)
					}
					for position, message := range before.History {
						if position >= len(request.History) || request.History[position].Content != message.Content {
							t.Fatalf("第 %d 題改寫了先前的歷史", index)
						}
					}
				}
				before = request
			}
		})
	}
}
