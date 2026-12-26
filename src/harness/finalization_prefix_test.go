package harness

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"AgenticService/src/domain"
)

// runToFinalization 執行兩個工具回合後進入收斂輪，回傳每次請求、執行過的工具與結果。
func runToFinalization(t *testing.T, mode ToolCallMode, reuse bool, configure func(*Runner), responses ...domain.ModelResponse) ([]domain.ModelRequest, []string, []domain.EngineEvent, domain.RunResult) {
	t.Helper()
	call := func(id string) domain.ModelResponse {
		if mode == ToolCallModeInstruction {
			return domain.ModelResponse{Content: instruction("directory_list", map[string]any{"path": id})}
		}
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: "directory_list", Arguments: map[string]any{"path": id}}}}
	}
	var executed []string
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "directory_list", ReadOnly: true}, {Name: "file_write"}}, execute: func(_ context.Context, _ domain.Session, c domain.ToolCall) (domain.ToolExecution, error) {
		executed = append(executed, c.Name)
		return domain.ToolExecution{ToolCallID: c.ID, ToolName: c.Name, Content: "觀察結果 " + fmt.Sprint(c.Arguments["path"])}, nil
	}}
	model := &scriptedModel{responses: append([]domain.ModelResponse{call("a"), call("b")}, responses...)}
	runner := newTestRunner(newMemorySessions(testSession()), model, tools)
	runner.Context.Capabilities = fixedCapabilities{ReusesPrefix: reuse}
	runner.ToolCallMode, runner.MaxAutonomousToolTurns, runner.Budget.MaxTurns = mode, 2, 10
	if configure != nil {
		configure(runner)
	}
	var events []domain.EngineEvent
	result, err := runner.Run(context.Background(), Input{RunID: "run_final", Session: testSession(), UserInput: "整理各目錄"}, func(event domain.EngineEvent) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return model.requests, executed, events, result
}

func forcesAnswer(request domain.ModelRequest) bool {
	return strings.Contains(request.PhasePrompt, "強制收斂階段") && len(request.Tools) == 0
}

// 收斂輪只在歷史後面附上指示，前面的內容不變；上游不必重新計算整份提示。
func TestFinalizationKeepsThePromptPrefix(t *testing.T) {
	for _, mode := range []ToolCallMode{ToolCallModeNative, ToolCallModeInstruction} {
		requests, executed, _, result := runToFinalization(t, mode, true, nil, domain.ModelResponse{Content: "目錄 a 與 b 已整理。"})
		if len(requests) != 3 || len(executed) != 2 || result.Message.Content != "目錄 a 與 b 已整理。" {
			t.Fatalf("%s：請求 %d 次、執行 %v、回答 %q", mode, len(requests), executed, result.Message.Content)
		}
		samePrefix(t, string(mode), requests[1], requests[2])
		if !strings.Contains(lastNote(requests[2]), "本輪不再接受新的工具呼叫") || strings.Contains(lastNote(requests[1]), "強制收斂") {
			t.Errorf("%s：收斂指示不在最後：%q", mode, lastNote(requests[2]))
		}
	}
}

// 模型仍要求工具時不得執行，也不得直接放棄；改用沒有工具的請求取得回答。
func TestFinalizationFallsBackWhenTheModelCallsTools(t *testing.T) {
	for _, mode := range []ToolCallMode{ToolCallModeNative, ToolCallModeInstruction} {
		stubborn := domain.ModelResponse{Content: "我再寫入一次。", ToolCalls: []domain.ToolCall{{ID: "w", Name: "file_write", Arguments: map[string]any{"path": "x"}}}}
		if mode == ToolCallModeInstruction {
			stubborn = domain.ModelResponse{Content: instruction("file_write", map[string]any{"path": "x"})}
		}
		requests, executed, events, result := runToFinalization(t, mode, true, nil, stubborn, domain.ModelResponse{Content: "依現有結果整理完成。"})
		if len(requests) != 4 || strings.Join(executed, ",") != "directory_list,directory_list" || result.Message.Content != "依現有結果整理完成。" {
			t.Fatalf("%s：請求 %d 次、執行 %v、回答 %q", mode, len(requests), executed, result.Message.Content)
		}
		if forcesAnswer(requests[2]) || !forcesAnswer(requests[3]) {
			t.Errorf("%s：應先沿用提示，再改用沒有工具的請求", mode)
		}
		// 有些上游不接受以 assistant 訊息結尾的請求。
		if history := requests[3].History; requests[3].UserPrompt == "" && history[len(history)-1].Role == "assistant" {
			t.Errorf("%s：請求以 assistant 訊息結尾", mode)
		}
		started, finished := 0, 0
		for _, event := range events {
			switch event.Type {
			case "tool.execution.start":
				started++
			case "turn.end":
				finished++
			}
		}
		if started != 2 || finished != 4 {
			t.Errorf("%s：工具開始 %d 次、回合結束 %d 次", mode, started, finished)
		}
	}
}

// 上游不能重用開頭、已是最後一個回合，或先前沒有遵守時，維持沒有工具的請求。
func TestFinalizationWithoutToolsWhenReuseDoesNotApply(t *testing.T) {
	answer := domain.ModelResponse{Content: "整理完成。"}
	for name, test := range map[string]struct {
		reuse     bool
		configure func(*Runner)
	}{
		"不能重用":   {reuse: false},
		"最後一個回合": {reuse: true, configure: func(r *Runner) { r.Budget.MaxTurns = 3 }},
	} {
		requests, _, _, _ := runToFinalization(t, ToolCallModeNative, test.reuse, test.configure, answer)
		if len(requests) != 3 || !forcesAnswer(requests[2]) {
			t.Errorf("%s：請求 %d 次，最後一次有 %d 個工具", name, len(requests), len(requests[len(requests)-1].Tools))
		}
	}
	evidence := promptCacheEvidence{}
	evidence.rejectFinal("p", "m")
	if !evidence.finalRejected("p", "m") || evidence.finalRejected("p", "other") {
		t.Error("只應記住沒有遵守的模型")
	}
	if evidence.observe("p", "other", domain.Usage{}); evidence.finalRejected("p", "m") {
		t.Error("換模型後應清除")
	}
}
