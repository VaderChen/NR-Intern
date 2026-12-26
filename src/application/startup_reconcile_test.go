package application

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// 事件檔依保留期清除後，每次重啟都補寫再清除一次，既浪費落盤次數，也會讓已刪除的中斷通知重新出現。
func TestReconcileLeavesPrunedRunsAlone(t *testing.T) {
	s, _, _ := eventSmokeService(t)
	root := t.TempDir()
	events, err := filestore.NewRunEventRepository(root)
	if err != nil {
		t.Fatal(err)
	}
	s.events = events
	notifications, err := filestore.NewNotificationRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.notifications = notifications
	s.notificationsEnabled.Store(true)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	total := RunEventRetention + 5
	// 編號越大越新；最舊的 5 筆超過保留數量。
	for index := range total {
		run := domain.Run{ID: fmt.Sprintf("run_%02d", index), SessionID: "session_events", AgentID: "agent_test", Status: domain.RunStatusCompleted, CreatedAt: start.Add(time.Duration(index) * time.Minute)}
		if index == 0 || index == total-1 {
			run.Status, run.Error = domain.RunStatusFailed, &domain.RunError{Code: "server_restarted", Message: "restart", Retryable: true}
		}
		if err := s.runs.Save(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	appendTestEvents(t, events, "run_01", "run.started", "message.end") // 超過保留數量，但事件檔還在。
	if err := s.reconcileTerminalEvents(t.Context()); err != nil {
		t.Fatal(err)
	}
	has := func(index int) bool {
		_, err := os.Stat(filepath.Join(root, "runs", "events", fmt.Sprintf("run_%02d.jsonl", index)))
		return err == nil
	}
	for index := range total {
		if want := index == 1 || index >= 5; has(index) != want {
			t.Errorf("第 %d 筆的事件檔存在為 %v，應為 %v", index, has(index), want)
		}
	}
	if last, err := s.lastRunEvent(t.Context(), "run_01"); err != nil || last.Type != "run.completed" || last.Sequence != 3 {
		t.Errorf("事件檔還在的 Run 沒有補上終止事件：%+v %v", last, err)
	}
	items, err := notifications.List(t.Context(), 100, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].RunID != fmt.Sprintf("run_%02d", total-1) {
		t.Errorf("只應該通知這次中斷的 Run：%+v", items)
	}
	// 真的有人讀取時仍然補齊。
	if _, values, _, err := s.ReadRunEventBatch(t.Context(), "run_02", 0); err != nil || len(values) != 1 || values[0].Type != "run.completed" {
		t.Errorf("讀取已清除的 Run：%+v %v", values, err)
	}
}

type unlistedEvents struct{ *filestore.RunEventRepository }

func (unlistedEvents) ListRunIDs() ([]string, error) { return nil, errors.New("無法列出") }

// 列不出事件檔時不能當成全部已清除，仍逐一檢查並補齊。
func TestReconcileChecksEveryRunWhenEventsCannotBeListed(t *testing.T) {
	s, _, _ := eventSmokeService(t)
	events, err := filestore.NewRunEventRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.events = unlistedEvents{events}
	for index := range RunEventRetention + 2 {
		run := domain.Run{ID: fmt.Sprintf("run_%02d", index), SessionID: "session_events", AgentID: "agent_test", Status: domain.RunStatusCompleted, CreatedAt: time.Unix(int64(index), 0)}
		if err := s.runs.Save(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	appendTestEvents(t, events, "run_00", "run.started")
	if err := s.reconcileTerminalEvents(t.Context()); err != nil {
		t.Fatal(err)
	}
	if last, err := s.lastRunEvent(t.Context(), "run_00"); err != nil || last.Type != "run.completed" {
		t.Errorf("沒有補上終止事件：%+v %v", last, err)
	}
}

// 一次取得所有對話的用量，結果必須與逐一查詢相同。
func TestSessionListUsageMatchesSingleSession(t *testing.T) {
	s, engine, _ := eventSmokeService(t)
	cost := 0.125
	for index := range 12 {
		id := fmt.Sprintf("session_%d", index%4)
		engine.sessions[id] = domain.Session{ID: id, AgentID: "agent_test"}
		run := domain.Run{ID: fmt.Sprintf("run_%02d", index), SessionID: id, AgentID: "agent_test", Status: domain.RunStatusCompleted, CreatedAt: time.Unix(int64(index), 0)}
		if index%4 != 3 { // 第 4 個對話沒有任何用量。
			run.Usage = &domain.RunUsage{ProviderID: "p", Model: fmt.Sprintf("m%d", index%3), InputTokens: 100 + index, OutputTokens: index, CacheReadTokens: 7 * index, EstimatedCostUSD: &cost}
		}
		if err := s.runs.Save(context.Background(), run); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := s.ListSessions(t.Context(), "agent_test")
	if err != nil || len(listed) < 4 {
		t.Fatalf("%d 個對話：%v", len(listed), err)
	}
	used := 0
	for _, session := range listed {
		single, err := s.decorateSessionUsage(t.Context(), session)
		if err != nil || !reflect.DeepEqual(single.Usage, session.Usage) {
			t.Errorf("%s 的用量不同：%+v %+v %v", session.ID, session.Usage, single.Usage, err)
		}
		if session.Usage != nil && session.Usage.InputTokens > 0 {
			used++
		}
	}
	if used != 3 {
		t.Errorf("%d 個對話有用量，應為 3", used)
	}
}
