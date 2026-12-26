package files

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type failingHistory struct{ ports.FileHistory }

func (failingHistory) BeforeWrite(context.Context, string, string, string, []byte) error {
	return errors.New("磁碟已滿")
}

// 寫入工具經由 Registry 執行時保存原本的內容；不在 Run 之內或保存失敗時照常寫入。
func TestFileToolsSavePreviousContent(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "sessions", "session_tools"), 0o750); err != nil {
		t.Fatal(err)
	}
	history, err := filestore.NewFileHistoryRepository(data)
	if err != nil {
		t.Fatal(err)
	}
	session := domain.Session{ID: "session_tools", PermissionProfile: "trusted", Metadata: map[string]any{"sandbox_roots": []string{root}}}
	execute := func(history ports.FileHistory, runID, name string, arguments map[string]any) {
		t.Helper()
		registry, err := tools.NewRegistry(tools.RegistryConfig{
			AllowElevated: true, Permissions: domain.PermissionPolicy{DefaultProfile: "default", ElevatedProfiles: []string{"trusted"}}, FileHistory: history,
		}, NewWriteTool(0), NewEditTool(0))
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		if runID != "" {
			ctx, _ = ports.WithRunResources(ctx, runID)
		}
		if result, err := registry.Execute(ctx, session, domain.ToolCall{ID: "call", Name: name, Arguments: arguments}, nil); err != nil || result.IsError {
			t.Fatalf("%s：%v %s", name, err, result.Content)
		}
	}
	execute(history, "", "file_write", map[string]any{"path": "a.txt", "content": "原本"})
	execute(history, "run_1", "file_edit", map[string]any{"path": "a.txt", "old_text": "原本", "new_text": "編輯"})
	execute(history, "run_1", "file_write", map[string]any{"path": "a.txt", "content": "覆寫", "overwrite": true})
	execute(history, "run_1", "file_write", map[string]any{"path": "new.txt", "content": "新檔"})
	execute(failingHistory{}, "run_1", "file_write", map[string]any{"path": "failed.txt", "content": "仍然寫入"})
	execute(nil, "run_1", "file_write", map[string]any{"path": "none.txt", "content": "沒有保存"})

	result, err := history.Restore(context.Background(), domain.FileRestoreInput{SessionID: session.ID, RunID: "run_1", Roots: []string{root}, Apply: true})
	if err != nil || len(result.Files) != 2 {
		t.Fatalf("%+v %v", result, err)
	}
	if content, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(content) != "原本" {
		t.Errorf("a.txt = %q %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("new.txt 應已移除：%v", err)
	}
	if content, _ := os.ReadFile(filepath.Join(root, "failed.txt")); string(content) != "仍然寫入" {
		t.Errorf("保存失敗時沒有寫入：%q", content)
	}
}
