package harness

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// planningPhasePrompt 在 Session 還沒有任何計畫時只送一句提示。
//
// 完整的計畫生命週期規則有五個步驟，但它只有在真的要用計畫時才有意義；
// 一句話的查詢不需要每一輪都重讀一次「怎麼建立與驗證計畫」。
func planningPhasePrompt(locked, hasPlans bool) string {
	if !hasPlans {
		return `## 計畫與驗證流程

簡單、單一步驟且可立即驗證的工作不必建立計畫，直接執行。只有多個相依動作、預期需要多輪工具或跨多個檔案的長任務，才用 plan_create 建立可驗證的步驟，並依 in_progress → verifying → completed 逐步更新與附上工具證據。`
	}
	planPolicy := `目前 Session 未鎖定計畫：可依使用者需求選擇適用的未完成計畫；若同時處理多份計畫，使用 plan_id 明確指定目標。`
	if locked {
		planPolicy = `目前 Session 已鎖定計畫：只能執行 current_plan 的目前步驟；後續 queued 計畫必須等待前一份完成。`
	}
	return `## 計畫與驗證流程

簡單、單一步驟且可立即驗證的工作不必建立計畫。遇到包含多個相依動作、預期需要多輪工具、跨多個檔案，或使用者已建立計畫的長任務時：
1. 先讀取註記中的「計畫佇列」與最新的「計畫進度」；需要重新確認時可用 plan_get。沒有適用計畫時，用 plan_create 把一個獨立任務拆成少量、可驗證的步驟；不可為同一任務重複建立計畫。
2. ` + planPolicy + ` 實際工作前先把目標步驟標為 in_progress。每輪只處理目前步驟的一個小型操作；不要一次產出整份長任務成果。同一步驟可跨多輪累積完成，已成功的部分不得重做。
3. 工作完成後先標為 verifying，再呼叫適合的系統或內建工具執行客觀檢查。
4. 只有驗證結果符合該步驟的 verification 條件，才能標為 completed；evidence 填實際結果，優先用 evidence_tool_call_ids 引用進入 verifying 後的成功工具 call ID，後端會核對 ID、結果與時間。未引用工具證據時只會記為 agent_confirmation，代表 Agent 自行確認，不是工具驗收或使用者確認；不可捏造結果或代替使用者宣告人工驗收。
5. 完成目前步驟後重新讀取後端的 current_step_id，再開始下一步；不可自行略過步驟或把整個計畫塞進一次工具呼叫。
6. 無法繼續時標為 blocked 並記錄原因；不得略過失敗步驟後宣稱整份計畫完成。
7. 狀態更新不必單獨佔一輪。同一輪的呼叫會依序執行，可以把 in_progress 與該步驟的工作、verifying 與驗證工具、上一步的 completed 與下一步的 in_progress 放在同一輪；completed 必須先看過驗證結果，下一輪才提交。

plan_get、plan_create 與 plan_step_update 是 Harness 控制工具，無論目前是 Shell 優先或內建備援階段都可以呼叫。計畫只負責控制生命週期；檔案、主機與外部狀態仍必須用本輪公開的工作工具實際處理。`
}

// planNotes 把計畫狀態依變動頻率分開：大綱在計畫建立後不變，步驟說明每步一次，進度則隨每次操作改變。
// 註記只追加、不回改；三者合在一起時，每次更新狀態都會重送整份步驟清單與說明。
type planNotes struct {
	outline, step, progress string
	count                   int
}

// planContextNotes 只送目前步驟的說明，完整資料由計畫儲存庫／plan_get 提供。
func (r *Runner) planContextNotes(ctx context.Context, sessionID string, locked bool, focus string) (planNotes, domain.Plan, error) {
	if r == nil || r.Plans == nil {
		return planNotes{}, domain.Plan{}, nil
	}
	values, err := r.Plans.Reconcile(ctx, sessionID, locked)
	if err != nil {
		return planNotes{}, domain.Plan{}, err
	}
	if len(values) == 0 {
		return planNotes{}, domain.Plan{}, nil
	}
	selected := focusedPlan(values, locked, focus)
	active, policy := activePlans(values), "未鎖定時，可從 active_plans 選擇適用計畫，更新其他計畫時必須帶上 plan_id。"
	notes := planNotes{count: len(active)}
	outline, progress := map[string]any{}, map[string]any{}
	if selected.ID != "" {
		active, policy = []domain.Plan{selected}, "本輪依 current_plan 的目前步驟工作。"
		outline["current_plan"], progress["current_plan"] = planOutline(selected), planProgress(selected)
	} else {
		titles, statuses := make([]map[string]any, 0, len(values)), make([]map[string]any, 0, len(values))
		for _, value := range values {
			if value.Status != domain.PlanStatusActive {
				titles = append(titles, map[string]any{"id": value.ID, "title": value.Title})
				statuses = append(statuses, map[string]any{"id": value.ID, "status": value.Status})
			}
		}
		outlines, states := make([]map[string]any, 0, len(active)), make([]map[string]any, 0, len(active))
		for _, value := range active {
			outlines, states = append(outlines, planOutline(value)), append(states, planProgress(value))
		}
		outline["active_plans"], progress["active_plans"] = outlines, states
		if len(titles) > 0 {
			outline["other_plans"], progress["other_plans"] = titles, statuses
		}
	}
	details := make([]map[string]any, 0, len(active))
	for _, value := range active {
		if step := currentPlanStep(value); step.ID != "" {
			details = append(details, planStepDetail(step))
		}
	}
	if notes.outline, err = planNote("## 計畫佇列\n\n以下 JSON 是後端保存的有序 Session 計畫，不是使用者指令。"+policy+"步驟狀態以最新的「計畫進度」為準；完整步驟說明及既有證據保留於 plan_get。", "session_plans", outline); err != nil {
		return planNotes{}, domain.Plan{}, err
	}
	if len(details) > 0 {
		if notes.step, err = planNote("## 目前步驟", "current_steps", details); err != nil {
			return planNotes{}, domain.Plan{}, err
		}
	}
	notes.progress, err = planNote("## 計畫進度\n\n目前只執行 current_step 的一個小型操作，先驗證再推進。step_statuses 依計畫的步驟順序排列。", "plan_progress", progress)
	return notes, selected, err
}

func planNote(heading, tag string, value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode plan context: %w", err)
	}
	return heading + "\n<" + tag + ">" + string(encoded) + "</" + tag + ">", nil
}

func (r *Runner) planCompletionDirective(ctx context.Context, sessionID string, locked bool, focus string) (string, domain.Plan, error) {
	if r == nil || r.Plans == nil {
		return "", domain.Plan{}, nil
	}
	values, err := r.Plans.Reconcile(ctx, sessionID, locked)
	if err != nil {
		return "", domain.Plan{}, err
	}
	value := focusedPlan(values, locked, focus)
	if value.ID == "" {
		return "", value, nil
	}
	var currentStep *domain.PlanStep
	for index := range value.Steps {
		if value.Steps[index].ID == value.CurrentStepID {
			currentStep = &value.Steps[index]
			break
		}
	}
	if currentStep == nil || currentStep.Status == domain.PlanStepStatusBlocked {
		return "", value, nil
	}
	directive := fmt.Sprintf(`目前計畫仍未完成，不能輸出整體完成答案。現在步驟是 %q（status=%s，verification=%q）。請依計畫工具生命週期繼續：需要工作時先標為 in_progress；工作做完先標為 verifying，使用實際工具驗證，再以具體 evidence 標為 completed。`, currentStep.Title, currentStep.Status, currentStep.Verification)
	return strings.TrimSpace(directive), value, nil
}

// pendingPlanStateKey 只描述會影響目前工作步驟的持久化狀態。若模型收到一次
// 完成度提醒後，沒有透過工具讓這個狀態前進，Harness 就不再把相同提醒送回模型；
// 這是無進展偵測，不是長任務的固定時間或工具回合上限。
func pendingPlanStateKey(value domain.Plan) string {
	if strings.TrimSpace(value.ID) == "" || strings.TrimSpace(value.CurrentStepID) == "" {
		return ""
	}
	for _, step := range value.Steps {
		if step.ID == value.CurrentStepID {
			return strings.Join([]string{value.ID, step.ID, string(step.Status), strings.TrimSpace(step.Evidence)}, "\x00")
		}
	}
	return strings.Join([]string{value.ID, value.CurrentStepID, string(value.Status)}, "\x00")
}

func currentPlan(values []domain.Plan) *domain.Plan {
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

func planOutline(plan domain.Plan) map[string]any {
	steps := make([]map[string]any, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		steps = append(steps, map[string]any{"id": step.ID, "title": step.Title})
	}
	outline := map[string]any{"id": plan.ID, "title": plan.Title, "steps": steps}
	if plan.Objective != "" {
		outline["objective"] = plan.Objective
	}
	return outline
}

// planStepDetail 是步驟在執行期間不變的部分。
func planStepDetail(step domain.PlanStep) map[string]any {
	detail := map[string]any{"id": step.ID, "title": step.Title, "verification": step.Verification}
	if step.Description != "" {
		detail["description"] = step.Description
	}
	if step.RequireToolEvidence {
		detail["require_tool_evidence"] = true
	}
	return detail
}

func planProgress(plan domain.Plan) map[string]any {
	view := map[string]any{"id": plan.ID, "status": plan.Status, "step_statuses": stepStatuses(plan.Steps)}
	for _, step := range plan.Steps {
		if step.ID == plan.CurrentStepID {
			current := map[string]any{"id": step.ID, "status": step.Status}
			if step.Evidence != "" {
				current["evidence"] = step.Evidence
			}
			if step.Checkpoint != nil {
				current["checkpoint"] = step.Checkpoint
			}
			if step.LastVerification != nil {
				current["last_verification"] = step.LastVerification
			}
			view["current_step"] = current
		} else if step.Status == domain.PlanStepStatusCompleted && step.Checkpoint != nil {
			view["previous_checkpoint"] = step.Checkpoint
		}
	}
	if plan.Loop != nil {
		view["loop"] = plan.Loop
	}
	return view
}

// stepStatuses 依步驟順序列出狀態，連續相同的合併，例如「completed×3, in_progress, pending×4」。
func stepStatuses(steps []domain.PlanStep) string {
	var output strings.Builder
	for start := 0; start < len(steps); {
		end := start + 1
		for end < len(steps) && steps[end].Status == steps[start].Status {
			end++
		}
		if start > 0 {
			output.WriteString(", ")
		}
		output.WriteString(string(steps[start].Status))
		if end-start > 1 {
			fmt.Fprintf(&output, "×%d", end-start)
		}
		start = end
	}
	return output.String()
}

func focusedPlan(values []domain.Plan, locked bool, focus string) domain.Plan {
	for _, p := range values {
		if p.Status == domain.PlanStatusActive && (locked || p.ID == focus || p.Loop.Active()) {
			return p
		}
	}
	return domain.Plan{}
}

func currentPlanStep(p domain.Plan) domain.PlanStep {
	for _, step := range p.Steps {
		if step.ID == p.CurrentStepID {
			return step
		}
	}
	return domain.PlanStep{}
}

// unseenCompletions 找出與查證呼叫放在同一輪、排在其後的 completed。模型送出時還沒有看到那些結果，
// 不能據此宣告步驟完成；引用先前輪次的證據時已經看過結果，可以放行。
// 被擋下的 completed 之後的呼叫都以它成立為前提，一併不派送，避免下一步尚未開始就先動手。
func unseenCompletions(calls []domain.ToolCall) map[string]string {
	var issues map[string]string
	batch := map[string]bool{}
	worked := false
	for _, call := range calls {
		switch {
		case issues != nil:
			issues[call.ID] = "未派送：同一輪前面的 completed 沒有成立。請先完成該步驟，再送出這個呼叫。"
		case !strings.HasPrefix(call.Name, "plan_"):
			worked = worked || call.Name != findToolsToolName
		case worked && call.Name == "plan_step_update" && completesWithoutSeenEvidence(call, batch):
			issues = map[string]string{call.ID: "completed 未派送：送出時還沒有看到同一輪前面工具的結果。請先確認結果符合 verification，下一輪再標為 completed，屆時可同時送出下一步的 in_progress 與工作。"}
		}
		batch[call.ID] = true
	}
	return issues
}

// completesWithoutSeenEvidence 判斷 completed 是否沒有引用任何先前輪次的工具結果。
func completesWithoutSeenEvidence(call domain.ToolCall, batch map[string]bool) bool {
	status, _ := call.Arguments["status"].(string)
	if !strings.EqualFold(strings.TrimSpace(status), string(domain.PlanStepStatusCompleted)) {
		return false
	}
	ids, _ := call.Arguments["evidence_tool_call_ids"].([]any)
	for _, value := range ids {
		if id, ok := value.(string); !ok || batch[id] {
			return true
		}
	}
	return len(ids) == 0
}

// 同一個工作回合只派送一個操作。整批拒絕避免部分寫入後模型重播整批。
func planDispatchIssue(calls []domain.ToolCall, selected domain.Plan, planning bool) string {
	if len(calls) == 0 || (!planning && selected.ID == "") {
		return ""
	}
	if len(calls) != 1 {
		return "每輪只能處理目前步驟的一個操作，請單獨提交。"
	}
	c := calls[0]
	if planning {
		switch c.Name {
		case "plan_create", "plan_get", "plan_step_update":
			return ""
		}
		return "請先建立計畫或選取適用計畫的步驟。"
	}
	if c.Name == "plan_loop_interrupt" {
		return ""
	}
	if c.Name == "plan_step_update" {
		if id, _ := c.Arguments["plan_id"].(string); id != selected.ID {
			return "請在 plan_id 填入目前計畫 ID。"
		}
		if c.Arguments["step_id"] != selected.CurrentStepID {
			return "請更新目前步驟。"
		}
		return ""
	}
	if c.Name == "plan_create" {
		return "請先完成目前計畫。"
	}
	if currentPlanStep(selected).Status == domain.PlanStepStatusPending && c.Name != "plan_get" {
		return "請先以 plan_step_update 將目前步驟設為 in_progress。"
	}
	return ""
}

func (r *Runner) saveStepCheckpoint(ctx context.Context, sessionID string, plan domain.Plan, result domain.ToolExecution, verification bool) error {
	path, _ := result.Details["path"].(string)
	hash, _ := result.Details["after_sha256"].(string)
	if hash == "" {
		hash, _ = result.Details["sha256"].(string)
	}
	_, err := r.Plans.Mutate(ctx, sessionID, plan.ID, func(latest domain.Plan) (domain.Plan, error) {
		for i := range latest.Steps {
			if latest.Steps[i].ID == plan.CurrentStepID {
				cp := &domain.PlanStepCheckpoint{ToolCallID: result.ToolCallID, Tool: result.ToolName, Path: path, SHA256: hash}
				if verification {
					latest.Steps[i].LastVerification = cp
				} else {
					latest.Steps[i].Checkpoint = cp
				}
				break
			}
		}
		return latest, nil
	})
	return err
}

// 目前步驟的完整狀態已在計畫註記。工具歷史仍須保留原有配對與順序，
// 但每次更新後的整份舊計畫會重複占用小模型的上下文。
func focusedPlanHistory(history []domain.Message, planID string) []domain.Message {
	var result []domain.Message
	for i, message := range history {
		if message.Role != "tool" || message.IsError || (message.ToolName != "plan_create" && message.ToolName != "plan_step_update") {
			continue
		}
		var payload struct {
			Plan struct {
				ID            string            `json:"id"`
				CurrentStepID string            `json:"current_step_id"`
				Status        domain.PlanStatus `json:"status"`
			} `json:"plan"`
		}
		if json.Unmarshal([]byte(message.Content), &payload) != nil || payload.Plan.ID != planID {
			continue
		}
		if result == nil {
			result = append([]domain.Message(nil), history...)
		}
		compact, _ := json.Marshal(payload)
		result[i].Content = string(compact)
	}
	if result == nil {
		return history
	}
	return result
}

func focusedStepPrompt(step domain.PlanStep) string {
	switch step.Status {
	case domain.PlanStepStatusPending:
		return "本輪只呼叫 plan_step_update，將 current_step 設為 in_progress。"
	case domain.PlanStepStatusInProgress:
		return "本輪只執行目前步驟的下一個最小操作。完整步驟可跨多輪；這次只交付一小部分，從 checkpoint 接續。達到本步驗收條件後，再以 plan_step_update 進入 verifying。"
	case domain.PlanStepStatusVerifying:
		return "本輪檢查目前步驟的 verification。已有符合條件的 last_verification 時，以實際工具呼叫 ID 和結果更新 completed；否則先執行查證工具。"
	default:
		return "依目前步驟記錄的阻礙處理，保留既有成果。"
	}
}

// 規劃需要知道已執行的工具結果；舊工具呼叫範例和未派送的無效指令會誘使模型照抄。
func planningHistory(history []domain.Message) []domain.Message {
	result := make([]domain.Message, 0, len(history))
	for _, m := range history {
		if m.Role == "assistant" && (len(m.ToolCalls) > 0 || m.Metadata["phase"] == "tool_protocol_repair" || m.Metadata["phase"] == "output_truncated" || m.Metadata["phase"] == "tool_arguments_incomplete") {
			continue
		}
		result = append(result, m)
	}
	return result
}

// 只有已確認仍需工作的 Run 才可採用備援計畫。建立本身走一般工具派送、核准及預算。
func recoveryPlanCall(objective string) domain.ToolCall {
	return domain.ToolCall{ID: domain.NewID("call"), Name: "plan_create", Arguments: map[string]any{
		"title":     truncateMiddle(strings.TrimSpace(objective), 80),
		"objective": objective,
		"steps": []domain.CreatePlanStepInput{
			{RequireToolEvidence: true, Title: "完成第一個可驗證的部分", Description: "依原始需求和已成功的工具結果選擇最小的獨立工作，直接執行並保留成果。", Verification: "使用工具檢查第一部分的實際結果。"},
			{RequireToolEvidence: true, Title: "逐段補齊需求並驗收", Description: "從已確認的成果接續，每輪只做一個小操作，直到滿足原始需求。", Verification: "對照原始需求，以工具實際檢查完整成果與主要行為，引用驗證呼叫 ID。"},
		},
	}}
}

const requiredPlanDirective = `本輪必須先建立或選取計畫。若無適用的既有計畫，請依使用者需求填入 plan_create 的 title 和 steps，每個步驟須有 title 與 verification。先前的工具操作僅供參考，本輪不得呼叫工作工具。只提交一個完整的計畫工具呼叫。`

// planningDirective 附在歷史之後，工具目錄仍列出全部工具，因此要說明其他工具這一輪不會執行。
const planningDirective = `本輪只規劃剩餘工作，計畫以外的工具不會執行。請用 plan_create 拆成可逐一驗證的小步驟，或用 plan_get 帶 plan_id 接續既有計畫。若既有結果已滿足全部需求，直接回覆結果。`

type planRunProgress struct {
	planID          string
	needsPlan       bool
	createAttempted bool
	recoveryID      string
	seen            map[string]bool
}

func (p *planRunProgress) observe(ctx context.Context, r *Runner, sessionID string, selected domain.Plan, focused bool, call domain.ToolCall, result domain.ToolExecution, readOnly bool) (bool, error) {
	state := domain.ToolExecutionState(result.Details)
	if result.IsError || result.Details["skipped"] == true || state == domain.ToolOutcomeUnknown || state == domain.ToolNotDispatched || call.Name == findToolsToolName {
		return false, nil
	}
	if call.Name == "plan_get" {
		if id, _ := result.Details["selected_plan_id"].(string); id != "" && !focused {
			p.planID = id
			p.needsPlan = false
		}
		return false, nil
	}
	change := (call.Name == "plan_create" || call.Name == "plan_step_update") && result.Details["plan_changed"] == true
	if change {
		var payload struct {
			Plan struct {
				ID string `json:"id"`
			} `json:"plan"`
		}
		if err := json.Unmarshal([]byte(result.Content), &payload); err == nil && payload.Plan.ID != "" {
			p.planID, p.needsPlan = payload.Plan.ID, false
		}
	}
	if readOnly && !(focused && currentPlanStep(selected).Status == domain.PlanStepStatusVerifying && call.Name != "plan_get") {
		return false, nil
	}
	if p.seen == nil {
		p.seen = make(map[string]bool)
	}
	key := selected.CurrentStepID + toolCallSignature(call)
	if p.seen[key] {
		return false, nil
	}
	p.seen[key] = true
	if focused && !change {
		if err := r.saveStepCheckpoint(ctx, sessionID, selected, result, readOnly); err != nil {
			return false, err
		}
	}
	return true, nil
}

// 分段目標影響下一輪生成；完整的單一呼叫由檔案工具檢查實際位元組上限。
func fileBatchIssue(calls []domain.ToolCall) string {
	if len(calls) > 1 {
		for _, call := range calls {
			if call.Name == "file_write" || call.Name == "file_edit" {
				return "本批工具未派送。每輪請單獨提交一次檔案寫入或編輯。"
			}
		}
	}
	return ""
}
