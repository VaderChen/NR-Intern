package httpapi_test

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestFileRestoreEndpoints(t *testing.T) {
	runtime := testRuntime(t, "")
	ctx := context.Background()
	workspaces, err := runtime.Application.ListWorkspaces(ctx)
	if err != nil || len(workspaces) == 0 {
		t.Fatalf("%v %v", workspaces, err)
	}
	session, err := runtime.Application.CreateSession(ctx, "general-agent", domain.CreateSessionInput{Title: "還原", WorkspaceID: workspaces[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	root, _ := session.Metadata["workspace_root"].(string)
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "a.txt")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("原本")
	if err := runtime.FileHistory.BeforeWrite(ctx, session.ID, "run_1", path, []byte("工具寫入")); err != nil {
		t.Fatal(err)
	}
	write("工具寫入")
	request := func(method, runID, body string) domain.FileRestore {
		t.Helper()
		response, _ := call(t, runtime, method, "/api/v1/sessions/"+session.ID+"/runs/"+runID+"/file-restore", body)
		var decoded struct {
			Data domain.FileRestore `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil || response.Code != http.StatusOK || len(decoded.Data.Files) != 1 {
			t.Fatalf("%s %s = %d %s", method, runID, response.Code, response.Body.String())
		}
		return decoded.Data
	}
	expect := func(want string) {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Errorf("內容 %q（%v），預期 %q", data, err, want)
		}
	}

	if value := request(http.MethodGet, "run_1", ""); value.Files[0].State != domain.FileRestoreReady || value.RestoreID != "" {
		t.Errorf("預覽：%+v", value)
	}
	expect("工具寫入")
	write("使用者改過")
	if value := request(http.MethodPost, "run_1", `{}`); value.Files[0].State != domain.FileRestoreChanged {
		t.Errorf("沒有同意時：%+v", value)
	}
	expect("使用者改過")
	restored := request(http.MethodPost, "run_1", `{"include_changed":true}`)
	if restored.Files[0].State != domain.FileRestoreDone || restored.RestoreID == "" {
		t.Errorf("還原：%+v", restored)
	}
	expect("原本")
	request(http.MethodPost, restored.RestoreID, `{}`)
	expect("使用者改過")

	for _, item := range []struct {
		method, target, body string
		want                 int
	}{
		{http.MethodGet, session.ID + "/runs/run_missing", "", http.StatusNotFound},
		{http.MethodGet, "session_missing/runs/run_1", "", http.StatusNotFound},
		{http.MethodPost, session.ID + "/runs/run_1", `{"unexpected":true}`, http.StatusBadRequest},
	} {
		if response, _ := call(t, runtime, item.method, "/api/v1/sessions/"+item.target+"/file-restore", item.body); response.Code != item.want {
			t.Errorf("%s %s = %d，預期 %d", item.method, item.target, response.Code, item.want)
		}
	}
}
