package harness

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type finishRun struct {
	runner   *Runner
	model    *scriptedModel
	sessions *memorySessions
	seen     []domain.RunFinish
	events   []domain.EngineEvent
}

func newFinishRun(responses ...domain.ModelResponse) *finishRun {
	f := &finishRun{model: &scriptedModel{responses: responses}, sessions: newMemorySessions(testSession())}
	f.runner = newTestRunner(f.sessions, f.model, &fakeTools{definitions: []domain.ToolDefinition{{Name: "edit"}, {Name: "check"}}})
	f.runner.ToolCallMode = ToolCallModeNative
	f.runner.Budget = domain.RunBudget{MaxTurns: 20}
	return f
}

// objects 依序回傳檢查結果；空字串代表合格，用完後沿用最後一個。
func (f *finishRun) objects(results ...string) {
	f.runner.BeforeFinish = func(_ context.Context, _ domain.Session, finish domain.RunFinish, started func()) (bool, string, error) {
		started()
		f.seen = append(f.seen, finish)
		return true, results[min(len(f.seen), len(results))-1], nil
	}
}

func (f *finishRun) run(t *testing.T) domain.RunResult {
	t.Helper()
	result, err := f.runner.Run(context.Background(), Input{RunID: "run", Session: testSession(), UserInput: "修正程式"}, func(event domain.EngineEvent) error {
		f.events = append(f.events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func editCall(id string) domain.ModelResponse {
	return domain.ModelResponse{StopReason: "tool_calls", ToolCalls: []domain.ToolCall{{ID: id, Name: "edit", Arguments: map[string]any{"id": id}}}}
}

func finalAnswer(text string) domain.ModelResponse { return domain.ModelResponse{Content: text} }

func TestFinishCheckSendsTheModelBackToWork(t *testing.T) {
	f := newFinishRun(editCall("a"), finalAnswer("已完成"), editCall("b"), finalAnswer("已修正"))
	f.objects("TestAdd 失敗", "")
	result := f.run(t)
	if result.Message.Content != "已修正" || len(f.model.requests) != 4 {
		t.Fatalf("回答 %q，%d 次請求", result.Message.Content, len(f.model.requests))
	}
	if check := result.Completion.FinishCheck; check == nil || check.Status != domain.FinishCheckPassed || check.Objections != 1 {
		t.Errorf("判定 %+v", check)
	}
	if want := (domain.RunFinish{RunID: "run", Answer: "已完成", Tools: []string{"edit"}}); len(f.seen) != 2 || f.seen[0].Answer != want.Answer ||
		f.seen[0].RunID != want.RunID || !slices.Equal(f.seen[0].Tools, want.Tools) || f.seen[1].Objections != 1 {
		t.Errorf("檢查程式收到 %+v", f.seen)
	}
	third, fourth := f.model.requests[2], f.model.requests[3]
	if !strings.Contains(steeringText(third), "TestAdd 失敗") {
		t.Errorf("下一輪必須看到原因：%s", steeringText(third))
	}
	// 指示加在訊息尾端，先前送過的內容不變，提示快取才能沿用。
	for index, request := range []domain.ModelRequest{third, fourth} {
		previous := f.model.requests[index+1]
		if request.SystemPrompt != previous.SystemPrompt || len(request.History) <= len(previous.History) ||
			!reflect.DeepEqual(request.History[:len(previous.History)], previous.History) {
			t.Errorf("第 %d 次請求改變了先前送過的內容", index+3)
		}
	}
	entries, err := f.sessions.ListEntries(context.Background(), "session_test")
	if err != nil {
		t.Fatal(err)
	}
	visible, recorded := []string{}, 0
	for _, entry := range entries {
		if entry.Type == domain.SessionEntryCompletionCheck && entry.Data["reason"] == finishCheckReason {
			recorded++
		}
		if entry.Message != nil && entry.Message.Role == "assistant" && entry.Message.Content != "" && entry.Message.Metadata["internal"] != true {
			visible = append(visible, entry.Message.Content)
		}
	}
	if recorded != 1 || !slices.Equal(visible, []string{"已修正"}) {
		t.Errorf("紀錄 %d 筆，對話顯示 %q", recorded, visible)
	}
}

func TestFinishCheckStopsWhenNothingChanges(t *testing.T) {
	for name, test := range map[string]struct {
		responses        []domain.ModelResponse
		prepare          func(*finishRun)
		requests, checks int
	}{
		"模型沒有再使用工具": {responses: []domain.ModelResponse{finalAnswer("已完成"), finalAnswer("無法處理")}, requests: 2, checks: 2},
		"超過次數上限": {responses: []domain.ModelResponse{finalAnswer("一"), editCall("a"), finalAnswer("二"), editCall("b"), finalAnswer("三"), editCall("c"), finalAnswer("四"), editCall("d"), finalAnswer("五")},
			requests: 7, checks: 4},
		"最後一輪": {responses: []domain.ModelResponse{finalAnswer("已完成")}, requests: 1, checks: 1,
			prepare: func(f *finishRun) { f.runner.Budget.MaxTurns = 1 }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFinishRun(test.responses...)
			if test.prepare != nil {
				test.prepare(f)
			}
			f.objects("測試失敗")
			result := f.run(t)
			if len(f.model.requests) != test.requests || len(f.seen) != test.checks {
				t.Errorf("%d 次請求、%d 次檢查", len(f.model.requests), len(f.seen))
			}
			if !strings.HasSuffix(result.Message.Content, "[結束前的檢查仍未通過]\n測試失敗") || result.Completion.FinishCheck.Status != domain.FinishCheckFailed {
				t.Errorf("使用者必須知道檢查沒有通過：%q %+v", result.Message.Content, result.Completion.FinishCheck)
			}
		})
	}
}

func TestFinishCheckThatCannotRunDoesNotBlock(t *testing.T) {
	f := newFinishRun(finalAnswer("已完成"))
	f.runner.BeforeFinish = func(context.Context, domain.Session, domain.RunFinish, func()) (bool, string, error) {
		return true, "", errors.New("超過 5 秒")
	}
	result := f.run(t)
	if len(f.model.requests) != 1 || !strings.Contains(result.Message.Content, "超過 5 秒") || result.Completion.FinishCheck.Status != domain.FinishCheckUnavailable {
		t.Errorf("%q %+v", result.Message.Content, result.Completion.FinishCheck)
	}
}

func TestFinishCheckLeavesOtherRunsAlone(t *testing.T) {
	f := newFinishRun(finalAnswer("你好"))
	f.runner.BeforeFinish = func(context.Context, domain.Session, domain.RunFinish, func()) (bool, string, error) {
		return false, "", nil
	}
	if result := f.run(t); result.Message.Content != "你好" || result.Completion != nil {
		t.Errorf("沒有適用的檢查時不可改變結果：%+v", result)
	}
	for _, event := range f.events {
		if event.Type == "run.finish_check" || event.Type == "agent.progress" {
			t.Errorf("多餘的事件 %s", event.Type)
		}
	}
	// 模型拒絕回答時沒有成果可檢查。
	f = newFinishRun(domain.ModelResponse{Content: "無法協助", StopReason: "refusal"})
	f.objects("測試失敗")
	if f.run(t); len(f.seen) != 0 {
		t.Error("拒絕回答不應檢查")
	}
}

// 沒有派送的呼叫不算用過工具，否則會為了被擋下的操作執行整套測試。
func TestFinishCheckCountsOnlyDispatchedTools(t *testing.T) {
	f := newFinishRun(editCall("a"), finalAnswer("已完成"))
	f.runner.BeforeTool = func(context.Context, domain.Session, domain.ToolCall) error { return errors.New("不允許") }
	f.objects("")
	f.run(t)
	if len(f.seen) != 1 || len(f.seen[0].Tools) != 0 {
		t.Errorf("%+v", f.seen)
	}
}
