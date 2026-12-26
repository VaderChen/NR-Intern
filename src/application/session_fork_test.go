package application

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"testing"
)

type forkingEngine struct {
	*fakeEngine
	input domain.ForkSessionInput
}

func (e *forkingEngine) ForkSession(_ context.Context, sessionID string, input domain.ForkSessionInput) (domain.Session, error) {
	e.input = input
	return domain.Session{ID: "session_forked", Title: input.Title}, nil
}

func TestForkSessionNamesTheBranchAndRefusesActiveRuns(t *testing.T) {
	service, engine := newTestService(t, lockedPolicy())
	ctx := context.Background()
	engine.sessions["session_1"] = domain.Session{ID: "session_1", Title: "月報"}
	if _, err := service.ForkSession(ctx, "session_1", domain.ForkSessionInput{}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("引擎不支援時：%v", err)
	}
	forking := &forkingEngine{fakeEngine: engine}
	registry, err := NewRegistry(forking)
	if err != nil {
		t.Fatal(err)
	}
	service.registry = registry
	session, err := service.ForkSession(ctx, "session_1", domain.ForkSessionInput{MessageID: "msg_1", Title: " "})
	if err != nil || session.Title != "月報 (2)" || forking.input.MessageID != "msg_1" {
		t.Errorf("分支 = %+v、%+v：%v", session, forking.input, err)
	}
	if session, err := service.ForkSession(ctx, "session_1", domain.ForkSessionInput{Title: "自訂"}); err != nil || session.Title != "自訂" {
		t.Errorf("自訂標題 = %q：%v", session.Title, err)
	}
	service.mu.Lock()
	service.active["run_1"] = activeRun{sessionID: "session_1"}
	service.mu.Unlock()
	if _, err := service.ForkSession(ctx, "session_1", domain.ForkSessionInput{}); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("工作進行中時：%v", err)
	}
	service.mu.Lock()
	delete(service.active, "run_1")
	service.mu.Unlock()
}

func TestForkedTitle(t *testing.T) {
	existing := []domain.Session{{Title: "月報"}, {Title: "月報 (2)"}, {Title: "月報 (3)"}, {Title: "草稿"}}
	for title, want := range map[string]string{"月報": "月報 (4)", "月報 (2)": "月報 (4)", "月報 (3)": "月報 (4)", "草稿": "草稿 (2)", "會議 (2026)": "會議 (2026) (2)", " (2)": "(2) (2)"} {
		if got := forkedTitle(title, existing); got != want {
			t.Errorf("%s → %s，應為 %s", title, got, want)
		}
	}
}
