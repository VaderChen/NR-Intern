package plans

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type GetTool struct{ Repository ports.PlanRepository }
type CreateTool struct {
	Repository ports.PlanRepository
	// Loops 用來擋下多輪執行期間的換計畫。nil 時不做這項檢查，
	// 讓沒有多輪功能的組裝方式維持原本行為。
	Loops ports.PlanLoopController
}
type UpdateStepTool struct {
	Repository ports.PlanRepository
	Sessions   ports.SessionRepository
}

func NewGetTool(repository ports.PlanRepository) *GetTool { return &GetTool{Repository: repository} }
func NewCreateTool(repository ports.PlanRepository) *CreateTool {
	return &CreateTool{Repository: repository}
}
func NewUpdateStepTool(repository ports.PlanRepository, sessions ...ports.SessionRepository) *UpdateStepTool {
	tool := &UpdateStepTool{Repository: repository}
	if len(sessions) > 0 {
		tool.Sessions = sessions[0]
	}
	return tool
}

func (t *GetTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name: "plan_get", Label: "讀取工作計畫", Version: "1.0.0", Category: "planning",
		Description: "讀取目前 Session 的全部結構化計畫與步驟狀態；是否只能執行 current_plan 取決於 Session 的鎖定計畫設定。",
		Platforms:   []string{"darwin", "linux", "windows"}, Capabilities: []string{"planning", "progress-tracking"}, ReadOnly: true,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"plan_id": map[string]any{"type": "string", "description": "選取一份既有計畫，讀取步驟與上次成功操作。省略則列出計畫。"}}},
	}
}

func (t *GetTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	if t == nil || t.Repository == nil {
		return failure(invocation.Call, "plan repository is unavailable"), nil
	}
	values, err := t.Repository.Reconcile(ctx, invocation.Session.ID, invocation.Session.LockPlans)
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	if id := stringArgument(invocation.Call.Arguments, "plan_id"); id != "" {
		value, err := findPlan(values, id)
		if err != nil {
			return failure(invocation.Call, err.Error()), nil
		}
		result, err := jsonExecution(invocation.Call, map[string]any{"plan": value})
		if err == nil && value.Status == domain.PlanStatusActive {
			result.Details["selected_plan_id"] = value.ID
		}
		return result, err
	}
	// 完整內容只列一次，其餘以 ID 指出。
	result := map[string]any{"plans": values}
	if current := activePlan(values); current != nil {
		result["current_plan_id"] = current.ID
	}
	if !invocation.Session.LockPlans {
		active := []string{}
		for _, value := range activePlans(values) {
			active = append(active, value.ID)
		}
		result["active_plan_ids"] = active
	}
	return jsonExecution(invocation.Call, result)
}

func (t *CreateTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name: "plan_create", Label: "建立工作計畫", Version: "1.0.0", Category: "planning",
		Description: "把獨立的長任務新增到計畫佇列尾端，並拆成可依序執行與驗證的步驟。每一步都必須提供可由工具確認的驗證條件；不要為同一任務重複建立計畫。" +
			"步驟是「這個任務要依序完成的幾件事」，每件事都有各自的產出與驗證條件。" +
			"**先規劃內容，再談次數，分成兩段**：這個工具只負責前者。" +
			"使用者說「跑五輪」「重複三次」時，不要把次數拆成步驟、也不要為了湊數量而切分——" +
			"照工作本身的結構拆好步驟，然後在回覆裡建議使用者用 LOOP 設定跑幾次。" +
			"LOOP 是計畫建立之後的另一個階段，由使用者啟動，與步驟數無關：" +
			"一次執行可能只推進半個步驟，也可能一次做完好幾個。",
		Platforms: []string{"darwin", "linux", "windows"}, Capabilities: []string{"planning", "decomposition", "verification-contract"},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title":     map[string]any{"type": "string"},
				"objective": map[string]any{"type": "string"},
				"steps": map[string]any{
					"type": "array", "minItems": 1, "maxItems": domain.MaxPlanSteps,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"title": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"},
							"verification":          map[string]any{"type": "string", "description": "完成後要用什麼客觀結果確認成功"},
							"require_tool_evidence": map[string]any{"type": "boolean", "description": "要求 Agent 引用真實驗證工具結果才能完成此步驟"},
						},
						"required": []string{"title", "verification"},
					},
				},
			},
			"required": []string{"title", "steps"},
		},
	}
}

func (t *CreateTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	if t == nil || t.Repository == nil {
		return failure(invocation.Call, "plan repository is unavailable"), nil
	}
	// 多輪執行期間不准換計畫。這是走鐘最直接的路徑：覺得原計畫不順就開一個新的，
	// 多輪機制會很開心地繼續跑，跑的卻已經是另一個任務，而且輪數還在算。
	if t.Loops != nil {
		if active, running := t.Loops.ActivePlanLoop(ctx, invocation.Session.ID); running {
			return failure(invocation.Call, "「"+active.Title+"」正在 LOOP 中，不能新建計畫。"+
				"要調整做法請用 plan_step_update 改步驟；真的要換任務，先用 plan_loop_interrupt 中止並說明原因，由使用者決定。"), nil
		}
	}
	if _, err := t.Repository.Reconcile(ctx, invocation.Session.ID, invocation.Session.LockPlans); err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	stepsData, err := json.Marshal(invocation.Call.Arguments["steps"])
	if err != nil {
		return failure(invocation.Call, "steps are invalid"), nil
	}
	var steps []domain.CreatePlanStepInput
	if err := json.Unmarshal(stepsData, &steps); err != nil {
		return failure(invocation.Call, "steps are invalid: "+err.Error()), nil
	}
	value, err := domain.NewPlan(invocation.Session.ID, domain.CreatePlanInput{
		Title: stringArgument(invocation.Call.Arguments, "title"), Objective: stringArgument(invocation.Call.Arguments, "objective"),
		CreatedBy: domain.PlanCreatedByAgent, Steps: steps,
	}, time.Now())
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	value, err = t.Repository.Create(ctx, value)
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	values, err := t.Repository.Reconcile(ctx, invocation.Session.ID, invocation.Session.LockPlans)
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	value, err = findPlan(values, value.ID)
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	nextAction := "available for selection with plan_id"
	if invocation.Session.LockPlans {
		nextAction = "queued behind the current active plan"
	}
	if value.Status == domain.PlanStatusActive {
		nextAction = "start the first pending step"
	}
	summary := planSummary(value)
	created := make([]map[string]any, 0, len(value.Steps))
	for _, step := range value.Steps {
		created = append(created, stepSummary(step))
	}
	summary["steps"] = created
	return jsonExecution(invocation.Call, map[string]any{"plan": summary, "next_action": nextAction})
}

func (t *UpdateStepTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name: "plan_step_update", Label: "更新計畫步驟", Version: "1.0.0", Category: "planning",
		Description: "更新指定計畫的步驟；鎖定計畫時未提供 plan_id 會使用 current_plan，未鎖定時建議明確指定 plan_id。合法流程是 pending→in_progress→verifying→completed。",
		Platforms:   []string{"darwin", "linux", "windows"}, Capabilities: []string{"progress-tracking", "verification-gate"},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"plan_id":                map[string]any{"type": "string", "description": "目標計畫 ID；省略時使用 current_plan"},
				"step_id":                map[string]any{"type": "string"},
				"status":                 map[string]any{"type": "string", "enum": []string{"in_progress", "verifying", "completed", "blocked", "skipped"}},
				"evidence":               map[string]any{"type": "string", "description": "completed 時填實際驗證結果；未引用工具證據時記為 Agent 自行確認，不代表人工驗收；blocked/skipped 時填原因"},
				"evidence_tool_call_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 32, "description": "工具驗收時引用成功呼叫 ID，由後端核對；省略時只能記為 Agent 自行確認"},
			},
			"required": []string{"step_id", "status"},
		},
	}
}

func (t *UpdateStepTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	if t == nil || t.Repository == nil {
		return failure(invocation.Call, "plan repository is unavailable"), nil
	}
	if stringArgument(invocation.Call.Arguments, "user_confirmation") != "" {
		return failure(invocation.Call, "工具不能代替使用者提供人工驗收。請引用工具證據，或明確記為 Agent 自行確認。"), nil
	}
	planID := stringArgument(invocation.Call.Arguments, "plan_id")
	if planID == "" {
		values, err := t.Repository.Reconcile(ctx, invocation.Session.ID, invocation.Session.LockPlans)
		if err != nil {
			return failure(invocation.Call, err.Error()), nil
		}
		current := activePlan(values)
		if current == nil {
			return failure(invocation.Call, "no active plan is available"), nil
		}
		planID = current.ID
	}
	value, err := t.Repository.Mutate(ctx, invocation.Session.ID, planID, func(value domain.Plan) (domain.Plan, error) {
		var proofs []domain.PlanEvidence
		if stringArgument(invocation.Call.Arguments, "status") == string(domain.PlanStepStatusCompleted) &&
			hasEvidenceToolCallIDs(invocation.Call.Arguments) {
			var err error
			proofs, err = t.verifyEvidence(ctx, invocation, value)
			if err != nil {
				return domain.Plan{}, err
			}
		}
		return domain.TransitionPlanStep(value, stringArgument(invocation.Call.Arguments, "step_id"), domain.UpdatePlanStepInput{
			Status: domain.PlanStepStatus(stringArgument(invocation.Call.Arguments, "status")), Evidence: stringArgument(invocation.Call.Arguments, "evidence"),
			VerifiedEvidence: proofs,
		}, time.Now())
	})
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	values, err := t.Repository.Reconcile(ctx, invocation.Session.ID, invocation.Session.LockPlans)
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	value, err = findPlan(values, value.ID)
	if err != nil {
		return failure(invocation.Call, err.Error()), nil
	}
	result := map[string]any{"plan": planSummary(value)}
	for _, step := range value.Steps {
		if step.ID == stringArgument(invocation.Call.Arguments, "step_id") {
			result["step"] = stepSummary(step)
		}
	}
	return jsonExecution(invocation.Call, result)
}

// planSummary 只回報變更後的位置。步驟清單與目前步驟的完整內容由 Harness 每輪提供，完整計畫由 plan_get 提供；
// 每次更新都重複整份計畫，會讓長任務的歷史很快被相同內容佔滿。
func planSummary(value domain.Plan) map[string]any {
	return map[string]any{"id": value.ID, "title": value.Title, "status": value.Status, "current_step_id": value.CurrentStepID}
}

func stepSummary(step domain.PlanStep) map[string]any {
	summary := map[string]any{"id": step.ID, "title": step.Title, "status": step.Status}
	if step.AcceptanceType != "" {
		summary["acceptance_type"] = step.AcceptanceType
	}
	return summary
}

func hasEvidenceToolCallIDs(arguments map[string]any) bool {
	value, ok := arguments["evidence_tool_call_ids"]
	if !ok || value == nil {
		return false
	}
	switch ids := value.(type) {
	case []any:
		return len(ids) > 0
	case []string:
		return len(ids) > 0
	default:
		return true
	}
}

func stringArgument(arguments map[string]any, key string) string {
	value, _ := arguments[key].(string)
	return strings.TrimSpace(value)
}

func activePlan(values []domain.Plan) *domain.Plan {
	for index := range values {
		if values[index].Status == domain.PlanStatusActive {
			return &values[index]
		}
	}
	return nil
}

func activePlans(values []domain.Plan) []domain.Plan {
	result := make([]domain.Plan, 0, len(values))
	for _, value := range values {
		if value.Status == domain.PlanStatusActive {
			result = append(result, value)
		}
	}
	return result
}

func findPlan(values []domain.Plan, planID string) (domain.Plan, error) {
	for _, value := range values {
		if value.ID == strings.TrimSpace(planID) {
			return value, nil
		}
	}
	return domain.Plan{}, fmt.Errorf("%w: plan %q", domain.ErrNotFound, planID)
}

func jsonExecution(call domain.ToolCall, value any) (domain.ToolExecution, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return domain.ToolExecution{}, fmt.Errorf("encode plan result: %w", err)
	}
	return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: string(data), Details: map[string]any{"plan_changed": call.Name != "plan_get"}}, nil
}

func failure(call domain.ToolCall, message string) domain.ToolExecution {
	return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: strings.TrimSpace(message), IsError: true}
}
