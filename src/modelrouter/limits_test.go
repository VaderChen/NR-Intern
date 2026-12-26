package modelrouter

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type catalogModel struct {
	calls  atomic.Int32
	window atomic.Int64
	list   func(context.Context, int32) (int64, error)
}

func (m *catalogModel) Stream(context.Context, domain.ModelRequest, ports.ModelEventSink) (domain.ModelResponse, error) {
	return domain.ModelResponse{}, nil
}

func (m *catalogModel) ListModels(ctx context.Context) ([]string, error) {
	window, err := m.list(ctx, m.calls.Add(1))
	if err == nil {
		m.window.Store(window)
	}
	return nil, err
}

func (m *catalogModel) provider() map[string]Provider {
	return map[string]Provider{"p": {Model: m, Limits: func(string) domain.ModelCapabilities {
		return domain.ModelCapabilities{ContextWindow: int(m.window.Load())}
	}}}
}

func newCatalogRouter(t *testing.T, list func(context.Context, int32) (int64, error)) (*Router, *catalogModel) {
	t.Helper()
	model := &catalogModel{list: list}
	router, err := New("p", model.provider())
	if err != nil {
		t.Fatal(err)
	}
	return router, model
}

func TestResolveModelLimitsSharesTheRunningProbe(t *testing.T) {
	release := make(chan struct{})
	router, model := newCatalogRouter(t, func(context.Context, int32) (int64, error) {
		<-release
		return 200_000, nil
	})
	var waiters sync.WaitGroup
	for range 8 {
		// 空白 Provider 代表預設值，必須與明確指定共用同一次查詢。
		for _, id := range []string{"p", ""} {
			waiters.Go(func() {
				router.ResolveModelLimits(context.Background(), id, "m", 10*time.Second)
				if got := router.Capabilities(id, "m").ContextWindow; got != 200_000 {
					t.Errorf("等待後仍不知道容量：%d", got)
				}
			})
		}
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	waiters.Wait()
	router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	if calls := model.calls.Load(); calls != 1 {
		t.Fatalf("目錄應只查詢一次，實際 %d 次", calls)
	}
}

func TestResolveModelLimitsRetriesThenBacksOff(t *testing.T) {
	router, model := newCatalogRouter(t, func(context.Context, int32) (int64, error) {
		return 0, errors.New("offline")
	})
	for range 5 {
		router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	}
	if calls := model.calls.Load(); calls != 2 {
		t.Fatalf("第一次失敗應立即重試，之後退避；實際 %d 次", calls)
	}
	router.limits.mu.Lock()
	probe := router.limits.values["p"]
	if wait := time.Until(probe.retryAt); wait <= 0 || wait > limitProbeMinRetry {
		t.Fatalf("退避時間不正確：%v", wait)
	}
	probe.failures, probe.retryAt = 50, time.Time{}
	router.limits.mu.Unlock()
	router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	router.limits.mu.Lock()
	wait := time.Until(probe.retryAt)
	router.limits.mu.Unlock()
	if wait <= 0 || wait > limitProbeMaxRetry {
		t.Fatalf("退避時間應有上限：%v", wait)
	}
}

func TestResolveModelLimitsStopsWaiting(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	router, model := newCatalogRouter(t, func(context.Context, int32) (int64, error) {
		<-release
		return 1, nil
	})
	started := time.Now()
	router.ResolveModelLimits(context.Background(), "p", "m", 0)
	router.ResolveModelLimits(context.Background(), "p", "m", 20*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	router.ResolveModelLimits(ctx, "p", "m", time.Minute)
	router.ResolveModelLimits(context.Background(), "missing", "m", time.Minute)
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("等待沒有上限：%v", elapsed)
	}
	if calls := model.calls.Load(); calls > 1 {
		t.Fatalf("取消其中一個 Run 不應另外查詢：%d", calls)
	}
}

func TestResolveModelLimitsAcceptsCatalogWithoutWindow(t *testing.T) {
	router, model := newCatalogRouter(t, func(context.Context, int32) (int64, error) { return 0, nil })
	for range 3 {
		router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	}
	if calls := model.calls.Load(); calls != 1 {
		t.Fatalf("上游不提供容量時不必重複查詢：%d", calls)
	}
	// 儲存設定後換成新的 adapter，必須重新查詢。
	if err := router.Replace("p", model.provider()); err != nil {
		t.Fatal(err)
	}
	router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	if calls := model.calls.Load(); calls != 2 {
		t.Fatalf("替換 Provider 後應重新查詢：%d", calls)
	}
}

type pendingModel struct {
	catalogModel
	pending atomic.Bool
}

func (m *pendingModel) ModelLimitsPending() bool { return m.pending.Load() }

// 模型尚未載入時稍後再查，取得視窗後就停止。
func TestResolveModelLimitsRetriesPendingModels(t *testing.T) {
	model := &pendingModel{}
	model.pending.Store(true)
	model.list = func(_ context.Context, call int32) (int64, error) {
		if call == 1 {
			return 0, nil
		}
		model.pending.Store(false)
		return 32_768, nil
	}
	router, err := New("p", map[string]Provider{"p": {Model: model, Limits: model.provider()["p"].Limits}})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	}
	if calls := model.calls.Load(); calls != 1 {
		t.Fatalf("間隔內不應重複查詢：%d", calls)
	}
	router.limits.mu.Lock()
	router.limits.values["p"].retryAt = time.Time{}
	router.limits.mu.Unlock()
	for range 3 {
		router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	}
	if calls := model.calls.Load(); calls != 2 || router.Capabilities("p", "m").ContextWindow != 32_768 {
		t.Fatalf("應再查一次並停止：%d", calls)
	}
}

// 換上新的 adapter 後必須重新查詢，其他 Provider 不受影響。
func TestReplaceProviderQueriesLimitsAgain(t *testing.T) {
	answer := func(context.Context, int32) (int64, error) { return 200_000, nil }
	router, _ := newCatalogRouter(t, answer)
	router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	replacement := &catalogModel{list: answer}
	if err := router.ReplaceProvider("p", replacement.provider()["p"]); err != nil {
		t.Fatal(err)
	}
	router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	if window := router.Capabilities("p", "m").ContextWindow; window != 200_000 || replacement.calls.Load() != 1 {
		t.Fatalf("替換後的容量 = %d，查詢 %d 次", window, replacement.calls.Load())
	}
}

// 容量來自拒收紀錄時，每次都再確認；目錄回報實際值後就不再查。
func TestResolveModelLimitsRechecksLearnedWindow(t *testing.T) {
	model := &catalogModel{list: func(_ context.Context, call int32) (int64, error) {
		if call < 3 {
			return 0, nil
		}
		return 32_768, nil
	}}
	router, err := New("p", map[string]Provider{"p": {Model: model, Limits: func(string) domain.ModelCapabilities {
		if window := int(model.window.Load()); window > 0 {
			return domain.ModelCapabilities{ContextWindow: window}
		}
		return domain.ModelCapabilities{ContextWindow: 4096, LearnedWindow: true}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		router.ResolveModelLimits(context.Background(), "p", "m", time.Second)
	}
	if window := router.Capabilities("p", "m").ContextWindow; window != 32_768 || model.calls.Load() != 3 {
		t.Fatalf("容量 = %d，查詢 %d 次", window, model.calls.Load())
	}
}
