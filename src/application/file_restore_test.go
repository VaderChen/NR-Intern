package application

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"slices"
	"testing"
)

type recordingHistory struct {
	ports.FileHistory
	input domain.FileRestoreInput
}

func (h *recordingHistory) Restore(_ context.Context, input domain.FileRestoreInput) (domain.FileRestore, error) {
	h.input = input
	return domain.FileRestore{RunID: input.RunID, Files: []domain.FileRestoreItem{{State: domain.FileRestoreDone}, {State: domain.FileRestoreChanged}}}, nil
}

type rootedProjects struct{ fakeProjects }

func (rootedProjects) Get(_ context.Context, id string) (domain.Project, error) {
	if id == "project_ram" {
		return domain.Project{ID: id, Ephemeral: true, RAMDiskSizeMB: 64}, nil
	}
	return domain.Project{ID: id, SandboxRoots: []string{"/project/a", "/project/b"}}, nil
}

type rootedSchedules struct{ ports.ScheduleRepository }

func (rootedSchedules) Get(_ context.Context, id string) (domain.Schedule, error) {
	if id != "schedule_1" {
		return domain.Schedule{}, domain.ErrNotFound
	}
	return domain.Schedule{ID: id, SandboxRoots: []string{"/schedule"}}, nil
}

type ramWorkspace struct {
	ports.EphemeralProjectWorkspace
}

func (ramWorkspace) Prepare(context.Context, string, int) (string, error) { return "/ram", nil }

func TestRestoreFilesUsesCurrentRootsAndRefusesActiveRuns(t *testing.T) {
	service, engine := newTestService(t, lockedPolicy())
	ctx := context.Background()
	add := func(session domain.Session) { engine.sessions[session.ID] = session }
	add(domain.Session{ID: "session_plain", Metadata: map[string]any{"workspace_root": "/private"}})
	if _, err := service.RestoreFiles(ctx, "session_plain", "run_1", true, false); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("沒有儲存時：%v", err)
	}
	history := &recordingHistory{}
	service.fileHistory, service.projects, service.schedules, service.ephemeralProjects = history, rootedProjects{}, rootedSchedules{}, ramWorkspace{}
	add(domain.Session{ID: "session_project", ProjectID: "project_1", Metadata: map[string]any{"workspace_root": "/private"}})
	add(domain.Session{ID: "session_ram", ProjectID: "project_ram", Metadata: map[string]any{"workspace_root": "/private"}})
	add(domain.Session{ID: "session_schedule", Metadata: map[string]any{"workspace_root": "/private", "schedule_id": "schedule_1"}})
	add(domain.Session{ID: "session_old_schedule", Metadata: map[string]any{"workspace_root": "/private", "schedule_id": "schedule_removed"}})
	for sessionID, want := range map[string][]string{
		"session_plain":        {"/private"},
		"session_project":      {"/project/a", "/project/b", "/private"},
		"session_ram":          {"/ram"},
		"session_schedule":     {"/schedule", "/private"},
		"session_old_schedule": {"/private"},
	} {
		result, err := service.RestoreFiles(ctx, sessionID, " run_1 ", true, true)
		if err != nil || len(result.Files) != 2 || !slices.Equal(history.input.Roots, want) || history.input.RunID != "run_1" || !history.input.Apply || !history.input.IncludeChanged || history.input.SessionID != sessionID {
			t.Errorf("%s：%+v %v", sessionID, history.input, err)
		}
	}
	if _, err := service.RestoreFiles(ctx, "session_plain", "run_1", false, false); err != nil || history.input.Apply || history.input.IncludeChanged {
		t.Errorf("預覽：%+v %v", history.input, err)
	}
	if _, err := service.RestoreFiles(ctx, "session_plain", " ", false, false); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("沒有 Run ID：%v", err)
	}
	if _, err := service.RestoreFiles(ctx, "session_missing", "run_1", false, false); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("對話不存在：%v", err)
	}
	service.mu.Lock()
	service.active["run_active"] = activeRun{sessionID: "session_plain", cancel: func() {}}
	service.mu.Unlock()
	history.input = domain.FileRestoreInput{}
	if _, err := service.RestoreFiles(ctx, "session_plain", "run_1", true, false); !errors.Is(err, domain.ErrConflict) || history.input.SessionID != "" {
		t.Errorf("執行中仍進行還原：%v", err)
	}
	service.mu.Lock()
	delete(service.active, "run_active")
	service.mu.Unlock()
}
