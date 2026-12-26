package httpapi_test

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestForkSessionEndpoint(t *testing.T) {
	runtime := testRuntime(t, "")
	ctx := context.Background()
	workspaces, err := runtime.Application.ListWorkspaces(ctx)
	if err != nil || len(workspaces) == 0 {
		t.Fatalf("%v %v", workspaces, err)
	}
	// forked_from 由後端寫入，建立對話時不可自行指定。
	session, err := runtime.Application.CreateSession(ctx, "general-agent", domain.CreateSessionInput{Title: "來源", WorkspaceID: workspaces[0].ID,
		Metadata: map[string]any{domain.SessionMetadataForkedFrom: map[string]any{"workspace_roots": []string{"/x"}}}})
	if err != nil || session.Metadata[domain.SessionMetadataForkedFrom] != nil {
		t.Fatalf("%+v %v", session, err)
	}
	path := "/api/v1/sessions/" + session.ID + "/fork"
	response, _ := call(t, runtime, http.MethodPost, path, `{}`)
	var decoded struct {
		Data domain.Session `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil || response.Code != http.StatusCreated || decoded.Data.ID == session.ID || decoded.Data.Title != "來源 (2)" || decoded.Data.WorkspaceID != session.WorkspaceID {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
	for body, want := range map[string]int{`{"message_id":"missing"}`: http.StatusNotFound, `{"unknown":1}`: http.StatusBadRequest} {
		if response, _ := call(t, runtime, http.MethodPost, path, body); response.Code != want {
			t.Errorf("%s = %d，應為 %d", body, response.Code, want)
		}
	}
}
