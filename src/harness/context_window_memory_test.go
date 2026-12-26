package harness

import (
	"AgenticService/src/domain"
	"context"
	"strings"
	"testing"
	"time"
)

// resolvingCapabilities 模擬模型目錄：查詢前不知道容量，查詢後才可能取得。
type resolvingCapabilities struct {
	window, resolved int
	waits            []time.Duration
}

func (c *resolvingCapabilities) Capabilities(string, string) domain.ModelCapabilities {
	return domain.ModelCapabilities{ContextWindow: c.window}
}

func (c *resolvingCapabilities) ResolveModelLimits(_ context.Context, _, _ string, wait time.Duration) {
	c.waits = append(c.waits, wait)
	c.window = c.resolved
}

// 重新啟動後目錄慢或失敗時，既有對話不可因容量未知而被壓縮；壓縮無法還原。
func TestRunKeepsHistoryWhileContextWindowIsUnknown(t *testing.T) {
	longAnswer := strings.Repeat("必須保留的重要細節。", 200)
	for name, test := range map[string]struct {
		before     int    // 重新啟動前已知的容量
		model      string // 重新啟動後使用的模型
		resolved   int    // 等待目錄後取得的容量
		wait       time.Duration
		compacted  bool
		nextWindow any // 新的 Run 記錄的容量
	}{
		"沿用上次確認的容量":      {before: 200_000, model: "m", wait: 0, nextWindow: 200_000},
		"沒有紀錄時等待目錄":      {model: "m", resolved: 200_000, wait: modelLimitWait, nextWindow: 200_000},
		"換了模型不可沿用":       {before: 200_000, model: "other", wait: modelLimitWait, compacted: true},
		"始終未知時使用後備預算":    {model: "m", wait: modelLimitWait, compacted: true},
		"沿用紀錄但目錄同時回報新容量": {before: 200_000, model: "m", resolved: 128_000, wait: 0, nextWindow: 128_000},
	} {
		t.Run(name, func(t *testing.T) {
			session := testSession()
			session.ProviderID, session.Model = "p", "m"
			sessions := newMemorySessions(session)
			run := func(capabilities *resolvingCapabilities) {
				model := &scriptedModel{responses: []domain.ModelResponse{{Content: longAnswer}}}
				runner := newTestRunner(sessions, model, &fakeTools{})
				runner.Context = &ContextManager{Model: model, Sessions: sessions, Capabilities: capabilities}
				if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: "接續工作"}, nil); err != nil {
					t.Fatal(err)
				}
			}
			for range 9 {
				// 尚未記錄容量的舊版對話以足夠大的宣告值執行，之後再移除紀錄。
				run(&resolvingCapabilities{window: max(test.before, 200_000)})
			}
			if test.before == 0 {
				for _, entry := range sessions.entries {
					delete(entry.Data, "context_window")
				}
			}
			session.Model = test.model
			capabilities := &resolvingCapabilities{resolved: test.resolved}
			run(capabilities)
			if len(capabilities.waits) != 1 || capabilities.waits[0] != test.wait {
				t.Errorf("等待目錄 %v，應為 %v", capabilities.waits, test.wait)
			}
			_, err := sessions.LatestEntryOfType(context.Background(), session.ID, domain.SessionEntryCompaction)
			if compacted := err == nil; compacted != test.compacted {
				t.Errorf("壓縮 = %v，應為 %v", compacted, test.compacted)
			}
			entry, err := sessions.LatestEntryOfType(context.Background(), session.ID, domain.SessionEntryOperationStarted)
			if err != nil || entry.Data["context_window"] != test.nextWindow {
				t.Errorf("記錄的容量 = %v，應為 %v（%v）", entry.Data["context_window"], test.nextWindow, err)
			}
		})
	}
}

// 已知容量時不可多一次目錄查詢或讀取。
func TestKnownContextWindowSkipsResolution(t *testing.T) {
	capabilities := &resolvingCapabilities{window: 128_000}
	manager := &ContextManager{Capabilities: capabilities}
	ctx := context.Background()
	if manager.withKnownLimit(ctx, testSession()) != ctx || len(capabilities.waits) != 0 {
		t.Fatal("容量已知仍查詢目錄")
	}
	if got := manager.knownWindow(ctx, testSession()); got != 128_000 {
		t.Fatalf("容量 = %d", got)
	}
	var missing *ContextManager
	if missing.withKnownLimit(ctx, testSession()) != ctx || missing.knownWindow(ctx, testSession()) != 0 {
		t.Fatal("沒有 ContextManager 時應維持原狀")
	}
}
