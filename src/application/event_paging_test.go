package application

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func appendTestEvents(t *testing.T, store *filestore.RunEventRepository, runID string, types ...string) {
	t.Helper()
	for index, kind := range types {
		if err := store.Append(context.Background(), domain.Event{ID: fmt.Sprint("evt_", index+1), Type: kind, RunID: runID, SessionID: "session_events", Sequence: int64(index + 1)}); err != nil {
			t.Fatal(err)
		}
	}
}

// 等待執行中的 Run 時，先前累積的多頁事件與之後新增的事件都必須依序送達。
func TestWaitRunDeliversEveryPageInOrder(t *testing.T) {
	s, _, _ := eventSmokeService(t)
	events, err := filestore.NewRunEventRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.events = events
	run := domain.Run{ID: "run_pages", SessionID: "session_events", AgentID: "agent_test", Status: domain.RunStatusRunning}
	if err := s.runs.Save(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	backlog := make([]string, 2*runEventPageSize+3)
	for index := range backlog {
		backlog[index] = "message.delta"
	}
	appendTestEvents(t, events, run.ID, backlog...)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	received := int64(0)
	_, err = s.WaitRun(ctx, run.ID, 0, func(event domain.Event) error {
		if received++; event.Sequence != received {
			return fmt.Errorf("第 %d 筆的序號是 %d", received, event.Sequence)
		}
		if received == int64(len(backlog)) {
			// 收完積存事件後才結束，確認仍會等待並送出新的事件。
			go func() {
				finished := run
				finished.Status = domain.RunStatusCompleted
				sequence := received
				s.finishTerminalRun(finished, &sequence)
			}()
		}
		return nil
	})
	if err != nil || received != int64(len(backlog))+1 {
		t.Fatalf("收到 %d 筆，應為 %d：%v", received, len(backlog)+1, err)
	}
}

// 啟動時只看末筆：缺少終止事件的照樣補齊，中段損壞的仍在實際讀取時隔離。
func TestReconcileReadsOnlyTheLastEvent(t *testing.T) {
	s, _, _ := eventSmokeService(t)
	root := t.TempDir()
	events, err := filestore.NewRunEventRepository(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run_complete", "run_unfinished", "run_damaged", "run_cut", "run_empty"} {
		if err := s.runs.Save(context.Background(), domain.Run{ID: id, SessionID: "session_events", AgentID: "agent_test", Status: domain.RunStatusCompleted}); err != nil {
			t.Fatal(err)
		}
	}
	appendTestEvents(t, events, "run_complete", "run.started", "run.completed")
	appendTestEvents(t, events, "run_unfinished", "run.started", "message.end")
	appendTestEvents(t, events, "run_damaged", "run.started", "message.end", "run.completed")
	appendTestEvents(t, events, "run_cut", "run.started")
	edit := func(id string, change func(string) string) {
		path := filepath.Join(root, "runs", "events", id+".jsonl")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(change(string(data))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	edit("run_damaged", func(data string) string { return strings.Replace(data, `"message.end"`, `"message.end`, 1) })
	edit("run_cut", func(data string) string { return data + `{"schema_version":"1.0","id":` })
	if s.events, err = filestore.NewRunEventRepository(root); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileTerminalEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"run_complete": 2, "run_unfinished": 3, "run_cut": 2, "run_empty": 1} {
		values, err := s.events.List(context.Background(), id, 0)
		if err != nil || len(values) != want || values[want-1].Type != "run.completed" {
			t.Errorf("%s：%d 筆，應為 %d 筆並以終止事件結尾：%v", id, len(values), want, err)
		}
	}
	if _, _, _, err := s.ReadRunEventBatch(context.Background(), "run_damaged", 0); err == nil || !strings.Contains(err.Error(), "損壞") {
		t.Errorf("中段損壞的事件紀錄沒有被隔離：%v", err)
	}
}
