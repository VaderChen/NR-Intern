package httpapi_test

import (
	"net/http"
	"testing"

	"AgenticService/src/domain"
)

func TestEntriesConversationView(t *testing.T) {
	runtime := testRuntime(t, "")
	workspaces, err := runtime.Application.ListWorkspaces(t.Context())
	if err != nil || len(workspaces) == 0 {
		t.Fatal(workspaces, err)
	}
	session, err := runtime.Application.CreateSession(t.Context(), "general-agent", domain.CreateSessionInput{Title: "合成對話", WorkspaceID: workspaces[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/sessions/" + session.ID + "/entries"
	recorder, decoded := call(t, runtime, http.MethodGet, path+"?view=conversation&after_sequence=0&limit=10", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	data := memoryData(t, decoded)
	if items, ok := data["items"].([]any); !ok || len(items) != 0 || data["has_more"] != false || data["next_after_sequence"] != float64(0) {
		t.Fatalf("空對話的回應不正確：%s", recorder.Body.String())
	}
	if recorder, _ = call(t, runtime, http.MethodGet, path+"?view=unknown", ""); recorder.Code != http.StatusBadRequest {
		t.Fatalf("未知的 view 應回傳 400，得到 %d", recorder.Code)
	}
	if recorder, _ = call(t, runtime, http.MethodGet, "/api/v1/sessions/session_missing/entries?view=conversation", ""); recorder.Code != http.StatusNotFound {
		t.Fatalf("不存在的對話應回傳 404，得到 %d", recorder.Code)
	}
}
