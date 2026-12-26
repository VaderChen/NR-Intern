package plans

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/tools"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestPlanToolsCreateAndEnforceVerificationLifecycle(t *testing.T) {
	repository, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewPlanRepository: %v", err)
	}
	session := domain.Session{ID: "session_1"}
	create := NewCreateTool(repository)
	created, err := create.Execute(context.Background(), tools.Invocation{
		Session: session,
		Call: domain.ToolCall{ID: "call_create", Name: "plan_create", Arguments: map[string]any{
			"title": "修改功能",
			"steps": []any{map[string]any{"title": "實作", "verification": "測試通過"}},
		}},
	}, nil)
	if err != nil || created.IsError {
		t.Fatalf("create execution = %#v, err = %v", created, err)
	}
	values, err := repository.List(context.Background(), session.ID)
	if err != nil || len(values) != 1 {
		t.Fatalf("List plans = %#v, err = %v", values, err)
	}
	value := values[0]
	update := NewUpdateStepTool(repository)
	completed, err := update.Execute(context.Background(), tools.Invocation{
		Session: session,
		Call: domain.ToolCall{ID: "call_complete", Name: "plan_step_update", Arguments: map[string]any{
			"step_id": value.Steps[0].ID, "status": "completed", "evidence": "claimed",
		}},
	}, nil)
	if err != nil {
		t.Fatalf("complete execution error: %v", err)
	}
	if !completed.IsError {
		t.Fatalf("complete before start/verify should be rejected")
	}
}

func TestPlanToolsPromoteNextQueuedPlanAfterVerifiedCompletion(t *testing.T) {
	repository, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewPlanRepository: %v", err)
	}
	session := domain.Session{ID: "session_queue"}
	create := NewCreateTool(repository)
	for _, title := range []string{"第一份", "第二份"} {
		execution, executeErr := create.Execute(context.Background(), tools.Invocation{
			Session: session,
			Call: domain.ToolCall{ID: "call_create_" + title, Name: "plan_create", Arguments: map[string]any{
				"title": title,
				"steps": []any{map[string]any{"title": "執行", "verification": "測試通過"}},
			}},
		}, nil)
		if executeErr != nil || execution.IsError {
			t.Fatalf("create %s = %#v, err = %v", title, execution, executeErr)
		}
	}
	values, err := repository.List(context.Background(), session.ID)
	if err != nil || len(values) != 2 {
		t.Fatalf("List = %#v, err = %v", values, err)
	}
	first := values[0]
	update := NewUpdateStepTool(repository)
	for _, input := range []map[string]any{
		{"status": "in_progress"},
		{"status": "verifying"},
		{"status": "completed", "evidence": "go test 通過"},
	} {
		input["plan_id"] = first.ID
		input["step_id"] = first.Steps[0].ID
		execution, executeErr := update.Execute(context.Background(), tools.Invocation{
			Session: session,
			Call:    domain.ToolCall{ID: "call_update", Name: "plan_step_update", Arguments: input},
		}, nil)
		if executeErr != nil || execution.IsError {
			t.Fatalf("update %v = %#v, err = %v", input, execution, executeErr)
		}
	}
	values, err = repository.List(context.Background(), session.ID)
	if err != nil || values[0].Status != domain.PlanStatusCompleted || values[1].Status != domain.PlanStatusActive {
		t.Fatalf("promoted plans = %#v, err = %v", values, err)
	}
}

// 更新步驟只回報位置，不重複整份計畫；完整內容由 plan_get 提供，且每份只列一次。
func TestPlanResultsDoNotRepeatTheWholePlan(t *testing.T) {
	repository, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session := domain.Session{ID: "session_compact"}
	execute := func(tool tools.NativeTool, name string, arguments map[string]any) string {
		t.Helper()
		result, err := tool.Execute(context.Background(), tools.Invocation{Session: session, Call: domain.ToolCall{ID: "call", Name: name, Arguments: arguments}}, nil)
		if err != nil || result.IsError {
			t.Fatalf("%s：%v %s", name, err, result.Content)
		}
		return result.Content
	}
	const detail = "只在計畫中保存的詳細說明"
	var steps []any
	for index := range 8 {
		steps = append(steps, map[string]any{"title": fmt.Sprintf("步驟 %d", index), "description": detail, "verification": "測試通過"})
	}
	created := execute(NewCreateTool(repository), "plan_create", map[string]any{"title": "計畫", "steps": steps})
	values, err := repository.List(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	value := values[0]
	for _, step := range value.Steps {
		if !strings.Contains(created, step.ID) {
			t.Fatalf("建立結果缺少步驟 ID：%s", created)
		}
	}
	for index, status := range []string{"in_progress", "verifying", "completed"} {
		content := execute(NewUpdateStepTool(repository), "plan_step_update", map[string]any{"step_id": value.Steps[0].ID, "status": status, "evidence": "go test 通過"})
		var update struct {
			Plan struct {
				ID            string
				Status        string
				CurrentStepID string `json:"current_step_id"`
			}
			Step struct{ ID, Status string }
		}
		if err := json.Unmarshal([]byte(content), &update); err != nil {
			t.Fatal(err)
		}
		current := value.Steps[0].ID
		if index == 2 {
			current = value.Steps[1].ID
		}
		if update.Plan.ID != value.ID || update.Plan.Status != "active" || update.Plan.CurrentStepID != current || update.Step.ID != value.Steps[0].ID || update.Step.Status != status {
			t.Errorf("更新為 %s 的結果 = %s", status, content)
		}
		if strings.Contains(content, detail) || len(content) > 500 {
			t.Errorf("更新結果重複了計畫內容（%d bytes）", len(content))
		}
	}
	listed := execute(NewGetTool(repository), "plan_get", nil)
	if got := strings.Count(listed, detail); got != len(value.Steps) {
		t.Errorf("說明出現 %d 次，預期每個步驟一次", got)
	}
	if !strings.Contains(listed, `"current_plan_id":"`+value.ID+`"`) || !strings.Contains(listed, `"active_plan_ids":["`+value.ID+`"]`) {
		t.Errorf("缺少目前計畫：%s", listed)
	}
}
