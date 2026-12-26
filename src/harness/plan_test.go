package harness

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunStopsRepeatingWhenActivePlanMakesNoProgress(t *testing.T) {
	session := testSession()
	session.LockPlans = true
	sessions := newMemorySessions(session)
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewPlanRepository: %v", err)
	}
	value, err := domain.NewPlan(session.ID, domain.CreatePlanInput{
		Title: "尚未完成的計畫", Steps: []domain.CreatePlanStepInput{{Title: "執行修改", Verification: "測試通過"}},
	}, time.Now())
	if err != nil {
		t.Fatalf("NewPlan: %v", err)
	}
	if _, err := plans.Create(context.Background(), value); err != nil {
		t.Fatalf("Create plan: %v", err)
	}
	model := &scriptedModel{responses: []domain.ModelResponse{
		{Content: "已完成"},
		{Content: "真的已完成"},
		{Content: "目前尚未依計畫完成。"},
	}}
	runner := newTestRunner(sessions, model, &fakeTools{})
	runner.Plans = plans
	result, err := runner.Run(context.Background(), Input{Session: session, UserInput: "執行長任務"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.BudgetExceeded != nil {
		t.Fatalf("budget result = %+v, want normal no-progress stop", result.BudgetExceeded)
	}
	if result.Message.Metadata["internal"] == true || result.Message.Metadata["termination"] != "plan_no_progress" || !strings.Contains(result.Message.Content, "計畫尚未完成") {
		t.Fatalf("final message must be visible: %+v", result.Message)
	}
	if len(model.requests) != 2 {
		t.Fatalf("model requests = %d, want one completion reminder and one visible stop", len(model.requests))
	}
	messages, err := sessions.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	internalChecks := 0
	for _, message := range messages {
		if message.Metadata != nil && message.Metadata["phase"] == "plan_completion_check" {
			internalChecks++
		}
	}
	if internalChecks != 1 {
		t.Fatalf("internal plan checks = %d, want exactly one for unchanged plan state", internalChecks)
	}
}

// 大綱與步驟說明不隨狀態改變，更新狀態時只有進度會重送。
func TestPlanNotesSeparateStableContentFromProgress(t *testing.T) {
	const later = "後續步驟的詳細內容"
	plan, err := domain.NewPlan("s", domain.CreatePlanInput{Title: "長任務", Objective: "保留原始需求", Steps: []domain.CreatePlanStepInput{
		{Title: "建立骨架", Description: "先建立檔案", Verification: "檔案存在"}, {Title: "補上功能", Description: later, Verification: "功能測試通過"}, {Title: "收尾", Verification: "全部通過"},
	}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if plan, err = plans.Create(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Plans: plans}
	read := func() planNotes {
		t.Helper()
		notes, selected, err := runner.planContextNotes(context.Background(), "s", true, "")
		if err != nil || selected.ID != plan.ID || notes.count != 1 {
			t.Fatalf("計畫註記 = %+v，選取 %q，%v", notes, selected.ID, err)
		}
		return notes
	}
	first := read()
	for _, want := range []string{"保留原始需求", "建立骨架", "補上功能", plan.Steps[2].ID} {
		if !strings.Contains(first.outline, want) {
			t.Errorf("大綱缺少 %q：%s", want, first.outline)
		}
	}
	if !strings.Contains(first.step, "先建立檔案") || !strings.Contains(first.step, "檔案存在") || !strings.Contains(first.progress, `"step_statuses":"pending×3"`) {
		t.Errorf("步驟或進度不完整：%s\n%s", first.step, first.progress)
	}
	if strings.Contains(first.outline+first.step+first.progress, later) {
		t.Error("不應送出其他步驟的說明")
	}
	previous := first
	for _, status := range []domain.PlanStepStatus{domain.PlanStepStatusInProgress, domain.PlanStepStatusVerifying, domain.PlanStepStatusCompleted} {
		if _, err = plans.Mutate(context.Background(), "s", plan.ID, func(value domain.Plan) (domain.Plan, error) {
			return domain.TransitionPlanStep(value, plan.Steps[0].ID, domain.UpdatePlanStepInput{Status: status, Evidence: "已確認"}, time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		next := read()
		if next.outline != first.outline || next.progress == previous.progress {
			t.Errorf("%s：大綱應不變、進度應更新：%s", status, next.progress)
		}
		if done := status == domain.PlanStepStatusCompleted; done == (next.step == first.step) {
			t.Errorf("%s：步驟說明只應在換步驟時更新：%s", status, next.step)
		}
		previous = next
	}
	if !strings.Contains(previous.progress, `"step_statuses":"completed, pending×2"`) || !strings.Contains(previous.step, later) {
		t.Errorf("換步驟後的註記 = %s\n%s", previous.step, previous.progress)
	}
}

// 狀態更新可以與工作放在同一輪，但不能在看到查證結果之前就宣告完成。
func TestUnseenCompletionsAllowBatchedStatusUpdates(t *testing.T) {
	update := func(id, status string, evidence ...any) domain.ToolCall {
		arguments := map[string]any{"plan_id": "p", "step_id": "s", "status": status}
		if len(evidence) > 0 {
			arguments["evidence_tool_call_ids"] = evidence
		}
		return domain.ToolCall{ID: id, Name: "plan_step_update", Arguments: arguments}
	}
	work := func(id string) domain.ToolCall { return domain.ToolCall{ID: id, Name: "shell_exec"} }
	for name, test := range map[string]struct {
		calls   []domain.ToolCall
		blocked []string
	}{
		"完成後開始下一步":  {[]domain.ToolCall{update("a", "completed"), update("b", "in_progress"), work("c")}, nil},
		"開始驗證並查證":   {[]domain.ToolCall{work("a"), update("b", "verifying"), work("c")}, nil},
		"尚未看到查證結果":  {[]domain.ToolCall{update("a", "verifying"), work("b"), update("c", "completed"), update("d", "in_progress"), work("e")}, []string{"c", "d", "e"}},
		"引用同一輪的結果":  {[]domain.ToolCall{work("a"), update("b", "completed", "a")}, []string{"b"}},
		"引用先前輪次的結果": {[]domain.ToolCall{work("a"), update("b", "completed", "earlier")}, nil},
		"載入工具不算查證":  {[]domain.ToolCall{{ID: "a", Name: findToolsToolName}, update("b", "completed")}, nil},
	} {
		issues := unseenCompletions(test.calls)
		if len(issues) != len(test.blocked) {
			t.Errorf("%s：擋下 %v，預期 %v", name, issues, test.blocked)
		}
		for _, id := range test.blocked {
			if issues[id] == "" {
				t.Errorf("%s：%s 應該擋下", name, id)
			}
		}
	}
}

// 被擋下的呼叫不得執行，且每個呼叫都要有對應結果，下一輪才能繼續。
func TestRunHoldsCompletionUntilVerificationIsSeen(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	model := &scriptedModel{responses: []domain.ModelResponse{
		{ToolCalls: []domain.ToolCall{
			{ID: "check", Name: "shell_exec", Arguments: map[string]any{"command": "test"}},
			{ID: "done", Name: "plan_step_update", Arguments: map[string]any{"plan_id": "p", "step_id": "s", "status": "completed", "evidence": "通過"}},
			{ID: "next", Name: "shell_exec", Arguments: map[string]any{"command": "next"}},
		}},
		{Content: "結束"},
	}}
	executed := []string{}
	runner := newTestRunner(sessions, model, &fakeTools{
		definitions: []domain.ToolDefinition{{Name: "shell_exec"}, {Name: "plan_step_update"}},
		execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			executed = append(executed, call.ID)
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
		},
	})
	if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: "執行"}, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Join(executed, ",") != "check" {
		t.Fatalf("執行了 %v，只應執行查證", executed)
	}
	messages, err := sessions.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, message := range messages {
		if message.Role == "tool" {
			results[message.ToolCallID] = message.Content
		}
	}
	if len(results) != 3 || !strings.Contains(results["done"], "completed 未派送") || !strings.Contains(results["next"], "未派送") {
		t.Fatalf("工具結果 = %v", results)
	}
}
