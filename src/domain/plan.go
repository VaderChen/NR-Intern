package domain

import (
	"fmt"
	"strings"
	"time"
)

type PlanStatus string

const (
	PlanStatusQueued    PlanStatus = "queued"
	PlanStatusActive    PlanStatus = "active"
	PlanStatusCompleted PlanStatus = "completed"
	PlanStatusPartial   PlanStatus = "partial"
	PlanStatusCanceled  PlanStatus = "canceled"
)

type PlanStepStatus string

const (
	PlanStepStatusPending    PlanStepStatus = "pending"
	PlanStepStatusInProgress PlanStepStatus = "in_progress"
	PlanStepStatusVerifying  PlanStepStatus = "verifying"
	PlanStepStatusCompleted  PlanStepStatus = "completed"
	PlanStepStatusBlocked    PlanStepStatus = "blocked"
	PlanStepStatusSkipped    PlanStepStatus = "skipped"
)

const (
	PlanCreatedByUser  = "user"
	PlanCreatedByAgent = "agent"
	MaxPlanSteps       = 50
)

// Plan 是 Session 內可持久化的工作契約。它不混入聊天訊息，讓 UI、Agent
// 與稽核流程都能讀取同一份結構化狀態。
type Plan struct {
	ID            string     `json:"id"`
	SessionID     string     `json:"session_id"`
	Title         string     `json:"title"`
	Objective     string     `json:"objective,omitempty"`
	Status        PlanStatus `json:"status"`
	CurrentStepID string     `json:"current_step_id,omitempty"`
	CreatedBy     string     `json:"created_by"`
	Steps         []PlanStep `json:"steps"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	Position      int        `json:"position"`
	// Loop 是多輪執行狀態，nil 代表沒有啟用。放在 Plan 上而不另開儲存：
	// PlanRepository 已接上 ProjectRoots，狀態因此自動跟著記憶體隔離專案的
	// RAM disk 走，不必再處理一次分流。
	Loop *PlanLoop `json:"loop,omitempty"`
}

// PlanStepCheckpoint 是目前步驟最近一次成功操作的索引；完整結果保存在 Session。
type PlanStepCheckpoint struct {
	ToolCallID string `json:"tool_call_id"`
	Tool       string `json:"tool"`
	Path       string `json:"path,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

type PlanStep struct {
	RequireToolEvidence   bool                `json:"require_tool_evidence,omitempty"`
	LastVerification      *PlanStepCheckpoint `json:"last_verification,omitempty"`
	Checkpoint            *PlanStepCheckpoint `json:"checkpoint,omitempty"`
	ID                    string              `json:"id"`
	Title                 string              `json:"title"`
	Description           string              `json:"description,omitempty"`
	Verification          string              `json:"verification"`
	Status                PlanStepStatus      `json:"status"`
	Evidence              string              `json:"evidence,omitempty"`
	StartedAt             *time.Time          `json:"started_at,omitempty"`
	CompletedAt           *time.Time          `json:"completed_at,omitempty"`
	VerificationStartedAt *time.Time          `json:"verification_started_at,omitempty"`
	VerifiedEvidence      []PlanEvidence      `json:"verified_evidence,omitempty"`
	AcceptanceType        string              `json:"acceptance_type,omitempty"`
}

// PlanEvidence 由後端查閱實際工具結果建立，不接受模型直接宣告。
type PlanEvidence struct {
	ToolCallID   string    `json:"tool_call_id"`
	ToolName     string    `json:"tool_name"`
	ResultSHA256 string    `json:"result_sha256"`
	ObservedAt   time.Time `json:"observed_at"`
}

type CreatePlanInput struct {
	Title     string                `json:"title"`
	Objective string                `json:"objective,omitempty"`
	CreatedBy string                `json:"created_by,omitempty"`
	Steps     []CreatePlanStepInput `json:"steps"`
}

type CreatePlanStepInput struct {
	RequireToolEvidence bool   `json:"require_tool_evidence,omitempty"`
	Title               string `json:"title"`
	Description         string `json:"description,omitempty"`
	Verification        string `json:"verification"`
}

type UpdatePlanStepInput struct {
	Status           PlanStepStatus `json:"status"`
	Evidence         string         `json:"evidence,omitempty"`
	VerifiedEvidence []PlanEvidence `json:"-"`
	UserConfirmation string         `json:"user_confirmation,omitempty"`
}

type ReorderPlansInput struct {
	PlanIDs []string `json:"plan_ids"`
}

func NewPlan(sessionID string, input CreatePlanInput, now time.Time) (Plan, error) {
	sessionID = strings.TrimSpace(sessionID)
	input.Title = strings.TrimSpace(input.Title)
	input.Objective = strings.TrimSpace(input.Objective)
	input.CreatedBy = strings.ToLower(strings.TrimSpace(input.CreatedBy))
	if sessionID == "" || input.Title == "" {
		return Plan{}, fmt.Errorf("%w: session_id and plan title are required", ErrInvalidInput)
	}
	if len(input.Steps) == 0 || len(input.Steps) > MaxPlanSteps {
		return Plan{}, fmt.Errorf("%w: plan must contain between 1 and %d steps", ErrInvalidInput, MaxPlanSteps)
	}
	if input.CreatedBy == "" {
		input.CreatedBy = PlanCreatedByUser
	}
	if input.CreatedBy != PlanCreatedByUser && input.CreatedBy != PlanCreatedByAgent {
		return Plan{}, fmt.Errorf("%w: unsupported plan creator %q", ErrInvalidInput, input.CreatedBy)
	}
	now = now.UTC()
	plan := Plan{
		ID:        NewID("plan"),
		SessionID: sessionID,
		Title:     input.Title,
		Objective: input.Objective,
		Status:    PlanStatusActive,
		CreatedBy: input.CreatedBy,
		Steps:     make([]PlanStep, 0, len(input.Steps)),
		CreatedAt: now,
		UpdatedAt: now,
	}
	for index, inputStep := range input.Steps {
		title := strings.TrimSpace(inputStep.Title)
		verification := strings.TrimSpace(inputStep.Verification)
		if title == "" || verification == "" {
			return Plan{}, fmt.Errorf("%w: step %d requires title and verification criteria", ErrInvalidInput, index+1)
		}
		plan.Steps = append(plan.Steps, PlanStep{
			ID:                  NewID("step"),
			Title:               title,
			Description:         strings.TrimSpace(inputStep.Description),
			RequireToolEvidence: inputStep.RequireToolEvidence,
			Verification:        verification,
			Status:              PlanStepStatusPending,
		})
	}
	plan.CurrentStepID = plan.Steps[0].ID
	return plan, nil
}

// TransitionPlanStep 強制逐步生命週期。完成步驟前一定要先進入 verifying，
// 並附上由實際檢查得到的 evidence；後續步驟在前一步結束前不能開始。
func TransitionPlanStep(plan Plan, stepID string, input UpdatePlanStepInput, now time.Time) (Plan, error) {
	if err := ValidatePlan(plan); err != nil {
		return Plan{}, err
	}
	if plan.Status != PlanStatusActive {
		return Plan{}, fmt.Errorf("%w: plan is %s", ErrConflict, plan.Status)
	}
	stepID = strings.TrimSpace(stepID)
	input.Evidence = strings.TrimSpace(input.Evidence)
	input.UserConfirmation = strings.TrimSpace(input.UserConfirmation)
	index := -1
	for stepIndex := range plan.Steps {
		if plan.Steps[stepIndex].ID == stepID {
			index = stepIndex
			break
		}
	}
	if index < 0 {
		return Plan{}, fmt.Errorf("%w: plan step %q", ErrNotFound, stepID)
	}
	for previousIndex := 0; previousIndex < index; previousIndex++ {
		status := plan.Steps[previousIndex].Status
		if status != PlanStepStatusCompleted && status != PlanStepStatusSkipped {
			return Plan{}, fmt.Errorf("%w: step %d must finish before step %d can change", ErrConflict, previousIndex+1, index+1)
		}
	}
	step := plan.Steps[index]
	now = now.UTC()
	switch input.Status {
	case PlanStepStatusInProgress:
		if step.Status != PlanStepStatusPending && step.Status != PlanStepStatusBlocked {
			return Plan{}, fmt.Errorf("%w: step %q is %s; legal next status is %s", ErrConflict, step.ID, step.Status, nextPlanStepStatus(step.Status))
		}
		if step.StartedAt == nil {
			step.StartedAt = timePointer(now)
		}
		step.Evidence = ""
		step.VerifiedEvidence = nil
		step.VerificationStartedAt = nil
		step.CompletedAt = nil
	case PlanStepStatusVerifying:
		if step.Status != PlanStepStatusInProgress {
			return Plan{}, fmt.Errorf("%w: step %q is %s; legal next status is %s", ErrConflict, step.ID, step.Status, nextPlanStepStatus(step.Status))
		}
		step.VerificationStartedAt = timePointer(now)
	case PlanStepStatusCompleted:
		if step.Status != PlanStepStatusVerifying {
			return Plan{}, invalidPlanTransition(step.Status, input.Status)
		}
		if input.Evidence == "" {
			return Plan{}, fmt.Errorf("%w: completing a plan step requires verification evidence", ErrInvalidInput)
		}
		if step.RequireToolEvidence && len(input.VerifiedEvidence) == 0 && input.UserConfirmation == "" {
			return Plan{}, fmt.Errorf("%w: 此步驟需要在 verifying 階段由工具實際查證，請引用 evidence_tool_call_ids", ErrInvalidInput)
		}
		if input.UserConfirmation != "" {
			step.AcceptanceType = "user_confirmation"
			step.VerifiedEvidence = nil
		} else if len(input.VerifiedEvidence) > 0 {
			if step.VerificationStartedAt == nil {
				return Plan{}, fmt.Errorf("%w: 工具驗證證據必須在 verifying 階段之後產生", ErrInvalidInput)
			}
			step.AcceptanceType = "tool_evidence"
		} else {
			// 在 Agent 與 USER 誠實合作的前提下，Agent 自身的確認也是有效驗收；
			// evidence 保留為可稽核的簡短說明，但不強迫特定格式。
			step.AcceptanceType = "agent_confirmation"
			step.VerifiedEvidence = nil
		}
		for _, proof := range input.VerifiedEvidence {
			if proof.ToolCallID == "" || proof.ToolName == "" || len(proof.ResultSHA256) != 64 || proof.ObservedAt.Before(*step.VerificationStartedAt) {
				return Plan{}, fmt.Errorf("%w: 工具驗證證據無效或已過期", ErrInvalidInput)
			}
		}
		step.VerifiedEvidence = append([]PlanEvidence(nil), input.VerifiedEvidence...)
		step.Evidence = input.Evidence
		step.CompletedAt = timePointer(now)
	case PlanStepStatusBlocked:
		if step.Status != PlanStepStatusInProgress && step.Status != PlanStepStatusVerifying {
			return Plan{}, invalidPlanTransition(step.Status, input.Status)
		}
		if input.Evidence == "" {
			return Plan{}, fmt.Errorf("%w: blocking a plan step requires the blocker as evidence", ErrInvalidInput)
		}
		step.Evidence = input.Evidence
	case PlanStepStatusSkipped:
		if step.Status != PlanStepStatusPending {
			return Plan{}, invalidPlanTransition(step.Status, input.Status)
		}
		if input.Evidence == "" {
			return Plan{}, fmt.Errorf("%w: skipping a plan step requires a reason", ErrInvalidInput)
		}
		step.Evidence = input.Evidence
		step.CompletedAt = timePointer(now)
	default:
		return Plan{}, fmt.Errorf("%w: unsupported plan step status %q", ErrInvalidInput, input.Status)
	}
	step.Status = input.Status
	plan.Steps[index] = step
	plan.UpdatedAt = now
	plan.CurrentStepID = ""
	allFinished := true
	allCompleted := true
	for _, candidate := range plan.Steps {
		if candidate.Status != PlanStepStatusCompleted {
			allCompleted = false
		}
		if candidate.Status != PlanStepStatusCompleted && candidate.Status != PlanStepStatusSkipped {
			allFinished = false
			if plan.CurrentStepID == "" {
				plan.CurrentStepID = candidate.ID
			}
		}
	}
	if allFinished {
		plan.Status = PlanStatusPartial
		if allCompleted {
			plan.Status = PlanStatusCompleted
		}
	}
	return plan, nil
}

func ValidatePlan(plan Plan) error {
	if strings.TrimSpace(plan.ID) == "" || strings.TrimSpace(plan.SessionID) == "" || strings.TrimSpace(plan.Title) == "" {
		return fmt.Errorf("%w: plan id, session id and title are required", ErrInvalidInput)
	}
	if len(plan.Steps) == 0 || len(plan.Steps) > MaxPlanSteps {
		return fmt.Errorf("%w: plan must contain between 1 and %d steps", ErrInvalidInput, MaxPlanSteps)
	}
	switch plan.Status {
	case PlanStatusQueued, PlanStatusActive, PlanStatusCompleted, PlanStatusPartial, PlanStatusCanceled:
	default:
		return fmt.Errorf("%w: unsupported plan status %q", ErrInvalidInput, plan.Status)
	}
	activeSteps := 0
	ids := map[string]struct{}{}
	for index, step := range plan.Steps {
		if strings.TrimSpace(step.ID) == "" || strings.TrimSpace(step.Title) == "" || strings.TrimSpace(step.Verification) == "" {
			return fmt.Errorf("%w: plan step %d is incomplete", ErrInvalidInput, index+1)
		}
		if _, exists := ids[step.ID]; exists {
			return fmt.Errorf("%w: duplicate plan step id %q", ErrInvalidInput, step.ID)
		}
		ids[step.ID] = struct{}{}
		if step.Status == PlanStepStatusInProgress || step.Status == PlanStepStatusVerifying || step.Status == PlanStepStatusBlocked {
			activeSteps++
		}
		if step.Status == PlanStepStatusCompleted && strings.TrimSpace(step.Evidence) == "" {
			return fmt.Errorf("%w: completed plan step %d has no verification evidence", ErrInvalidInput, index+1)
		}
	}
	if activeSteps > 1 {
		return fmt.Errorf("%w: only one plan step can be active", ErrConflict)
	}
	return nil
}

func PlanHasProgress(plan Plan) bool {
	for _, step := range plan.Steps {
		if step.Status != PlanStepStatusPending {
			return true
		}
	}
	return false
}

func PlanIsTerminal(plan Plan) bool {
	return plan.Status == PlanStatusCompleted || plan.Status == PlanStatusPartial || plan.Status == PlanStatusCanceled
}

// invalidPlanTransition 要把「現在在哪、下一步能往哪走」一次講完。
//
// 實測反覆出現的三種寫法：in_progress → completed（跳過 verifying）、
// pending → verifying（跳過 in_progress）、verifying → verifying。舊訊息只說
// 這條路不通，模型無從得知該送什麼，於是換一個同樣不通的值再試一次——
// 一個步驟要耗掉兩三個回合才走得動，而 LOOP 的推進判定又看步驟有沒有變。
func invalidPlanTransition(from, to PlanStepStatus) error {
	return fmt.Errorf("%w: plan step cannot transition from %s to %s. %s",
		ErrConflict, from, to, planStepNextMove(from))
}

// planStepNextMove 說明從目前狀態能往哪裡走，以及那一步需要什麼。
func planStepNextMove(from PlanStepStatus) string {
	const lifecycle = "步驟生命週期是 pending → in_progress → verifying → completed，一次只走一格"
	switch from {
	case PlanStepStatusPending:
		return lifecycle + "：請先送 in_progress 開始執行；確定不做這一步則送 skipped"
	case PlanStepStatusInProgress:
		return lifecycle + "：請先送 verifying 表示開始查證，查證通過後再送一次 completed，附上 evidence 與實際成功結果的 evidence_tool_call_ids；卡住則送 blocked 並把阻礙寫進 evidence"
	case PlanStepStatusVerifying:
		return "下一步只有 completed（附上查證得到的 evidence 與 evidence_tool_call_ids）或 blocked（把阻礙寫進 evidence）；重送 verifying 不會有任何變化"
	case PlanStepStatusBlocked:
		return lifecycle + "：阻礙排除後請先送 in_progress 重新開始"
	case PlanStepStatusCompleted, PlanStepStatusSkipped:
		return "這個步驟已經結束，狀態不會再變；要往下推進請改下一個步驟"
	}
	return ""
}

func timePointer(value time.Time) *time.Time {
	copy := value
	return &copy
}

func nextPlanStepStatus(status PlanStepStatus) PlanStepStatus {
	switch status {
	case PlanStepStatusPending, PlanStepStatusBlocked:
		return PlanStepStatusInProgress
	case PlanStepStatusInProgress:
		return PlanStepStatusVerifying
	case PlanStepStatusVerifying:
		return PlanStepStatusCompleted
	default:
		return ""
	}
}
