package filestore

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func forkSource(t *testing.T) (*SessionRepository, domain.Session, string) {
	t.Helper()
	repository, err := NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := repository.Create(context.Background(), "agent", domain.CreateSessionInput{Title: "來源", WorkspaceID: "workspace_1"})
	if err != nil {
		t.Fatal(err)
	}
	return repository, session, session.Metadata["workspace_root"].(string)
}

func forkRun(run string, root string) []domain.SessionEntry {
	message := func(id, role, content string, metadata map[string]any) domain.SessionEntry {
		return domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: run + id, Role: role, Content: content, Reasoning: "思考 " + run, Metadata: metadata}}
	}
	return []domain.SessionEntry{
		{Type: domain.SessionEntryOperationStarted, Data: map[string]any{"operation_id": run}},
		message("_question", "user", "問題 "+run, nil),
		message("_tool", "tool", "已寫入 "+root+"/out.txt", map[string]any{"produced_paths": []any{root + "/out.txt", "/other" + root, root + "2/out.txt"}}),
		message("_answer", "assistant", "回答 "+run, nil),
		{Type: domain.SessionEntryOperationFinished, Data: map[string]any{"operation_id": run, "path": root}},
	}
}

// 分支包含指定訊息所在的整次工作與更早的內容；文字原樣保留，只更新對話 ID 與檔案位置。
func TestForkCopiesTheConversationUpToTheRun(t *testing.T) {
	ctx := context.Background()
	repository, source, root := forkSource(t)
	for _, run := range []string{"run_1", "run_2", "run_3"} {
		if _, err := repository.AppendEntries(ctx, source.ID, forkRun(run, root)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "資料", "空"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "資料", "a.sh"), []byte("內容"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(root, "link")); err != nil {
		t.Log("略過符號連結：", err)
	}
	images := filepath.Join(filepath.Dir(root), imageDirectory)
	if err := os.MkdirAll(images, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(images, "image_1.png"), []byte("圖片"), 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(filepath.Dir(root), sessionEntriesFile))
	if err != nil {
		t.Fatal(err)
	}

	for name, test := range map[string]struct {
		message string
		runs    int
	}{"提問": {"run_2_question", 2}, "回答": {"run_2_answer", 2}, "最後一則": {"run_3_answer", 3}, "整段對話": {"", 3}} {
		t.Run(name, func(t *testing.T) {
			forked, err := repository.Fork(ctx, source.ID, test.message, domain.CreateSessionInput{Title: "分支", WorkspaceID: "workspace_1"})
			if err != nil {
				t.Fatal(err)
			}
			entries, err := repository.ListEntries(ctx, forked.ID)
			if err != nil || len(entries) != 5*test.runs {
				t.Fatalf("紀錄 %d 筆：%v", len(entries), err)
			}
			target := forked.Metadata["workspace_root"].(string)
			for _, entry := range entries {
				if entry.SessionID != forked.ID || entry.Message != nil && entry.Message.SessionID != forked.ID {
					t.Fatalf("對話 ID 沒有更新：%+v", entry)
				}
			}
			tool := entries[2].Message
			if tool.Content != "已寫入 "+root+"/out.txt" {
				t.Errorf("改寫了對話內容：%s", tool.Content)
			}
			if paths := tool.Metadata["produced_paths"].([]any); paths[0] != target+"/out.txt" || paths[1] != "/other"+root || paths[2] != root+"2/out.txt" || entries[4].Data["path"] != target {
				t.Errorf("檔案位置 = %v", paths)
			}
			// 除了對話 ID 與檔案位置，每一行都與來源相同。
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(target), sessionEntriesFile))
			if err != nil {
				t.Fatal(err)
			}
			want := strings.ReplaceAll(string(before), source.ID, "SESSION")
			if got := strings.ReplaceAll(strings.ReplaceAll(string(raw), source.ID, "SESSION"), forked.ID, "SESSION"); !strings.HasPrefix(want, got) {
				t.Errorf("複製的紀錄與來源不同：\n%s", got)
			}
			if data, err := os.ReadFile(filepath.Join(target, "資料", "a.sh")); err != nil || string(data) != "內容" {
				t.Errorf("檔案沒有複製：%v", err)
			}
			if info, err := os.Stat(filepath.Join(target, "資料", "空")); err != nil || !info.IsDir() {
				t.Errorf("空的資料夾沒有複製：%v", err)
			}
			if _, err := os.Lstat(filepath.Join(target, "link")); !errors.Is(err, os.ErrNotExist) {
				t.Error("不應複製符號連結")
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(target), imageDirectory, "image_1.png")); err != nil {
				t.Errorf("圖片沒有複製：%v", err)
			}
			stored, err := repository.Get(ctx, forked.ID)
			if err != nil {
				t.Fatal(err)
			}
			if roots := previousRoots(stored); !slices.Equal(roots, []string{root, target}) {
				t.Errorf("記錄的資料夾 = %v", roots)
			}
			// 分支可以繼續，序號接在複製的紀錄之後。
			added, err := repository.AppendEntry(ctx, forked.ID, domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "new", Role: "user", Content: "繼續"}})
			if err != nil || added.Sequence != entries[len(entries)-1].Sequence+1 {
				t.Errorf("新增的序號 = %d：%v", added.Sequence, err)
			}
		})
	}
	if after, err := os.ReadFile(filepath.Join(filepath.Dir(root), sessionEntriesFile)); err != nil || string(after) != string(before) {
		t.Errorf("改動了來源對話：%v", err)
	}
}

// 分支的分支仍要說明最早的資料夾；沒有提到的資料夾不必記錄。
func TestForkRemembersMentionedWorkspaces(t *testing.T) {
	ctx := context.Background()
	repository, source, root := forkSource(t)
	if _, err := repository.AppendEntries(ctx, source.ID, forkRun("run_1", root)); err != nil {
		t.Fatal(err)
	}
	first, err := repository.Fork(ctx, source.ID, "", domain.CreateSessionInput{Title: "一"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := repository.Fork(ctx, first.ID, "", domain.CreateSessionInput{Title: "二"})
	if err != nil {
		t.Fatal(err)
	}
	if origin := second.Metadata[domain.SessionMetadataForkedFrom].(domain.SessionOrigin); origin.SessionID != first.ID || !slices.Contains(origin.WorkspaceRoots, root) {
		t.Errorf("來源 = %+v", origin)
	}

	plain, err := repository.Create(ctx, "agent", domain.CreateSessionInput{Title: "沒有提到資料夾"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.AppendEntry(ctx, plain.ID, domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "m", Role: "user", Content: "你好"}}); err != nil {
		t.Fatal(err)
	}
	forked, err := repository.Fork(ctx, plain.ID, "", domain.CreateSessionInput{Title: "三"})
	if err != nil {
		t.Fatal(err)
	}
	if origin := forked.Metadata[domain.SessionMetadataForkedFrom].(domain.SessionOrigin); len(origin.WorkspaceRoots) != 0 {
		t.Errorf("不必記錄的資料夾：%v", origin.WorkspaceRoots)
	}
}

// 失敗時不留下只有一部分內容的對話。
func TestFailedForkLeavesNothing(t *testing.T) {
	ctx := context.Background()
	repository, source, root := forkSource(t)
	if _, err := repository.AppendEntries(ctx, source.ID, forkRun("run_1", root)); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Fork(ctx, source.ID, "missing", domain.CreateSessionInput{Title: "分支"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("找不到訊息時回傳 %v", err)
	}
	large, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}
	err = errors.Join(large.Truncate(maxForkBytes+1), large.Close())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Fork(ctx, source.ID, "", domain.CreateSessionInput{Title: "分支"}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("資料夾過大時回傳 %v", err)
	}
	if err := os.Remove(filepath.Join(root, "large")); err != nil {
		t.Fatal(err)
	}
	// 尾端有來源不明的半筆紀錄時，與其他讀取操作相同，不略過也不修復。
	entries, err := os.OpenFile(filepath.Join(filepath.Dir(root), sessionEntriesFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = entries.WriteString(`{"sequence":6,"type":"mess`)
	if err := errors.Join(err, entries.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Fork(ctx, source.ID, "", domain.CreateSessionInput{Title: "分支"}); err == nil {
		t.Error("略過了寫到一半的紀錄")
	}
	directories, err := os.ReadDir(repository.root)
	if err != nil || len(directories) != 1 {
		t.Errorf("留下 %d 個對話目錄：%v", len(directories), err)
	}
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(root), sessionMetadataFile)); err != nil || !json.Valid(data) {
		t.Errorf("來源的設定檔：%v", err)
	}
}

// 記憶體隔離專案的分支同樣只放在隔離的位置。
func TestForkKeepsVolatileSessionsIsolated(t *testing.T) {
	ctx := context.Background()
	repository, defaultRoot, volatileRoot := twoRootRepository(t)
	repository.SetSessionIDFactory(func(_ context.Context, projectID string) (string, error) {
		if projectID != "project_e" {
			return domain.NewID("session"), nil
		}
		return domain.NewID("session_e"), nil
	})
	source, err := repository.Create(ctx, "agent", domain.CreateSessionInput{Title: "來源", ProjectID: "project_e"})
	if err != nil {
		t.Fatal(err)
	}
	root := source.Metadata["workspace_root"].(string)
	if _, err := repository.AppendEntries(ctx, source.ID, forkRun("run_1", root)); err != nil {
		t.Fatal(err)
	}
	forked, err := repository.Fork(ctx, source.ID, "", domain.CreateSessionInput{Title: "分支", ProjectID: source.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	if copied, err := repository.ListEntries(ctx, forked.ID); err != nil || len(copied) != 5 {
		t.Errorf("複製 %d 筆紀錄：%v", len(copied), err)
	}
	if target := forked.Metadata["workspace_root"].(string); !strings.HasPrefix(target, volatileRoot) {
		t.Errorf("分支放在 %s", target)
	}
	if left, err := os.ReadDir(defaultRoot); err == nil && len(left) != 0 {
		t.Errorf("一般位置留下 %d 個目錄", len(left))
	}
}
