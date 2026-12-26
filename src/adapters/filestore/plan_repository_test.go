package filestore

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPlanRepositoryPersistsOrderedPlansAndPromotesNext(t *testing.T) {
	repository, err := NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewPlanRepository: %v", err)
	}
	first := newTestPlan(t, "session_1", "第一份")
	second := newTestPlan(t, "session_1", "第二份")
	first, err = repository.Create(context.Background(), first)
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	second, err = repository.Create(context.Background(), second)
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if first.Status != domain.PlanStatusActive || second.Status != domain.PlanStatusQueued {
		t.Fatalf("statuses = %s, %s", first.Status, second.Status)
	}

	for _, status := range []domain.PlanStepStatus{
		domain.PlanStepStatusInProgress,
		domain.PlanStepStatusVerifying,
		domain.PlanStepStatusCompleted,
	} {
		first, err = domain.TransitionPlanStep(first, first.Steps[0].ID, domain.UpdatePlanStepInput{
			Status: status, Evidence: map[bool]string{true: "測試通過"}[status == domain.PlanStepStatusCompleted],
		}, time.Now())
		if err != nil {
			t.Fatalf("TransitionPlanStep(%s): %v", status, err)
		}
		first, err = repository.Update(context.Background(), first)
		if err != nil {
			t.Fatalf("Update(%s): %v", status, err)
		}
	}
	values, err := repository.List(context.Background(), "session_1")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(values) != 2 || values[0].Status != domain.PlanStatusCompleted || values[1].Status != domain.PlanStatusActive {
		t.Fatalf("promoted plans = %#v", values)
	}
	if values[0].Position != 0 || values[1].Position != 1 {
		t.Fatalf("positions = %d, %d", values[0].Position, values[1].Position)
	}
	if err := repository.Delete(context.Background(), "session_1", first.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := repository.Get(context.Background(), "session_1", first.ID); err == nil {
		t.Fatalf("Get deleted plan should fail")
	}
}

func TestPlanRepositoryMigratesLegacySinglePlanOnWrite(t *testing.T) {
	repository, err := NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewPlanRepository: %v", err)
	}
	legacy := newTestPlan(t, "session_legacy", "舊計畫")
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	path, err := repository.path(legacy.SessionID)
	if err != nil {
		t.Fatalf("path: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	values, err := repository.List(context.Background(), legacy.SessionID)
	if err != nil || len(values) != 1 || values[0].ID != legacy.ID {
		t.Fatalf("legacy list = %#v, err = %v", values, err)
	}
	if _, err := repository.Create(context.Background(), newTestPlan(t, legacy.SessionID, "新計畫")); err != nil {
		t.Fatalf("Create after legacy: %v", err)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var migrated planFile
	if err := json.Unmarshal(stored, &migrated); err != nil {
		t.Fatalf("Unmarshal migrated: %v", err)
	}
	if migrated.Version != planFileVersion || len(migrated.Plans) != 2 {
		t.Fatalf("migrated file = %#v", migrated)
	}
}

func TestPlanRepositoryRejectsDemotingStartedActivePlan(t *testing.T) {
	repository, err := NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatalf("NewPlanRepository: %v", err)
	}
	first, err := repository.Create(context.Background(), newTestPlan(t, "session_order", "進行中"))
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	second, err := repository.Create(context.Background(), newTestPlan(t, "session_order", "排隊中"))
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	first, err = domain.TransitionPlanStep(first, first.Steps[0].ID, domain.UpdatePlanStepInput{Status: domain.PlanStepStatusInProgress}, time.Now())
	if err != nil {
		t.Fatalf("TransitionPlanStep: %v", err)
	}
	if _, err := repository.Update(context.Background(), first); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if _, err := repository.Reorder(context.Background(), first.SessionID, []string{second.ID, first.ID}); err == nil {
		t.Fatalf("Reorder should reject demoting a started active plan")
	}
}

func newTestPlan(t *testing.T, sessionID, title string) domain.Plan {
	t.Helper()
	value, err := domain.NewPlan(sessionID, domain.CreatePlanInput{
		Title: title, Steps: []domain.CreatePlanStepInput{{Title: "步驟", Verification: "檢查結果"}},
	}, time.Now())
	if err != nil {
		t.Fatalf("NewPlan: %v", err)
	}
	return value
}

// 執行中的對話每一輪都會整理計畫；沒有變動時不重寫檔案，也不重新解析。
func TestPlanRepositoryReconcileWritesOnlyChanges(t *testing.T) {
	ctx := context.Background()
	repository, err := NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const session = "session_reconcile"
	for _, title := range []string{"甲", "乙"} {
		if _, err := repository.Create(ctx, newTestPlan(t, session, title)); err != nil {
			t.Fatal(err)
		}
	}
	path, err := repository.path(session)
	if err != nil {
		t.Fatal(err)
	}
	stat := func() os.FileInfo {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	reconcile := func(locked bool) []domain.Plan {
		t.Helper()
		values, err := repository.Reconcile(ctx, session, locked)
		if err != nil || len(values) != 2 {
			t.Fatalf("Reconcile = %d 份，%v", len(values), err)
		}
		return values
	}
	before := stat()
	values := reconcile(true)
	if values[1].Status != domain.PlanStatusQueued || !os.SameFile(before, stat()) {
		t.Fatalf("沒有變動時不應重寫：%v", values[1].Status)
	}
	// 呼叫端就地修改回傳值，不可影響之後的讀取。
	values[0].Steps[0].Title, values[0].Status = "被改掉", domain.PlanStatusCanceled
	if again := reconcile(true); again[0].Steps[0].Title == "被改掉" || again[0].Status != domain.PlanStatusActive {
		t.Fatalf("快取被呼叫端修改：%+v", again[0])
	}
	// 設定改變時要寫回，之後讀到的也是新狀態。
	if values := reconcile(false); values[1].Status != domain.PlanStatusActive || os.SameFile(before, stat()) {
		t.Fatalf("解除鎖定後應寫回：%v", values[1].Status)
	}
	if values, err := repository.List(ctx, session); err != nil || values[1].Status != domain.PlanStatusActive {
		t.Fatalf("寫回後仍讀到舊狀態：%v", err)
	}
	// 還原備份等外部取代也要重新讀取。
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", []byte(strings.Replace(string(data), `"甲"`, `"丙"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if values := reconcile(false); values[0].Title != "丙" {
		t.Fatalf("外部取代後仍讀到舊內容：%q", values[0].Title)
	}
	if err := repository.DeleteSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if values, err := repository.List(ctx, session); err != nil || len(values) != 0 {
		t.Fatalf("刪除後仍讀到 %d 份，%v", len(values), err)
	}
}

func TestPlanRepositoryReconcileMigratesLegacyFile(t *testing.T) {
	repository, err := NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	legacy := newTestPlan(t, "session_legacy_reconcile", "舊計畫")
	legacy.Status, legacy.Position = domain.PlanStatusActive, 0
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	path, err := repository.path(legacy.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Reconcile(context.Background(), legacy.SessionID, true); err != nil {
		t.Fatal(err)
	}
	var migrated planFile
	if data, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &migrated); err != nil || migrated.Version != planFileVersion || len(migrated.Plans) != 1 {
		t.Fatalf("舊格式應在整理時改寫：%s", data)
	}
}

// 刪除後計畫內容不應留在記憶體快取。
func TestPlanRepositoryForgetsDeletedPlans(t *testing.T) {
	ctx := context.Background()
	repository, err := NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, remove := range []func(domain.Plan) error{
		func(plan domain.Plan) error { return repository.Delete(ctx, plan.SessionID, plan.ID) },
		func(plan domain.Plan) error { return repository.DeleteSession(ctx, plan.SessionID) },
	} {
		plan, err := domain.NewPlan("session", domain.CreatePlanInput{Title: "計畫", Steps: []domain.CreatePlanStepInput{{Title: "步驟", Verification: "通過"}}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if plan, err = repository.Create(ctx, plan); err != nil {
			t.Fatal(err)
		}
		if _, err := repository.List(ctx, "session"); err != nil || len(repository.parsed.items) != 1 {
			t.Fatalf("讀取後應保留解析結果：%d，%v", len(repository.parsed.items), err)
		}
		if err := remove(plan); err != nil || len(repository.parsed.items) != 0 {
			t.Fatalf("刪除後仍保留 %d 份，%v", len(repository.parsed.items), err)
		}
	}
}
