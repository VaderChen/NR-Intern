package httpapi_test

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunStreamRepairsMissingTerminalWithoutChangingProtocolSmoke(t *testing.T) {
	for _, status := range []domain.RunStatus{domain.RunStatusCompleted, domain.RunStatusFailed, domain.RunStatusCanceled} {
		t.Run(string(status), func(t *testing.T) {
			runtime := testRuntime(t, "")
			run := domain.Run{ID: "run_stream_smoke", SessionID: "session_synthetic", AgentID: "agent_synthetic", Status: status}
			if err := runtime.Runs.Save(context.Background(), run); err != nil {
				t.Fatal(err)
			}
			if err := runtime.Events.Append(context.Background(), domain.Event{ID: "evt_synthetic", Type: "run.started", RunID: run.ID, SessionID: run.SessionID, Sequence: 1}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			request := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+run.ID+"/events", nil).WithContext(ctx)
			request.Header.Set("Last-Event-ID", "1")
			response := httptest.NewRecorder()
			runtime.HTTPHandler.ServeHTTP(response, request)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(body, "event: run."+string(status)+"\n") || !strings.Contains(body, "id: 2\n") || strings.Contains(body, "event: run.started") {
				t.Fatalf("串流格式或增量重播錯誤：%d %s", response.Code, body)
			}
			request = httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+run.ID+"/events", nil).WithContext(ctx)
			request.Header.Set("Last-Event-ID", "2")
			response = httptest.NewRecorder()
			runtime.HTTPHandler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Body.Len() != 0 {
				t.Fatalf("重連重複送出終態：%d %s", response.Code, response.Body.String())
			}
			events, err := runtime.Events.List(ctx, run.ID, 0)
			if err != nil || len(events) != 2 {
				t.Fatalf("補寫重複：%v %v", events, err)
			}
		})
	}
}

// 事件數超過一頁時，已結束的 Run 仍須依序送完全部事件，並在最後補上缺少的終止事件。
func TestRunStreamReplaysEveryPageOnce(t *testing.T) {
	runtime := testRuntime(t, "")
	const count = 700
	run := domain.Run{ID: "run_stream_pages", SessionID: "session_synthetic", AgentID: "agent_synthetic", Status: domain.RunStatusCompleted}
	if err := runtime.Runs.Save(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	for sequence := int64(1); sequence <= count; sequence++ {
		if err := runtime.Events.Append(context.Background(), domain.Event{ID: fmt.Sprint("evt_", sequence), Type: "message.delta", RunID: run.ID, SessionID: run.SessionID, Sequence: sequence}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	response := httptest.NewRecorder()
	runtime.HTTPHandler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+run.ID+"/events", nil).WithContext(ctx))
	want := int64(1)
	for _, line := range strings.Split(response.Body.String(), "\n") {
		if value, ok := strings.CutPrefix(line, "id: "); ok {
			if value != fmt.Sprint(want) {
				t.Fatalf("第 %d 筆的序號是 %s", want, value)
			}
			want++
		}
	}
	if want != count+2 || !strings.HasSuffix(strings.TrimSpace(response.Body.String()), "}") || strings.Count(response.Body.String(), "event: run.completed\n") != 1 {
		t.Fatalf("送出 %d 筆，應為 %d 筆且只有一筆終止事件", want-1, count+1)
	}
}
