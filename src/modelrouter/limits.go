package modelrouter

import (
	"context"
	"strings"
	"sync"
	"time"
)

// 模型目錄決定 Context 預算。容量未知時只能用很小的後備預算，既有對話會立刻被壓縮，
// 而且壓縮無法還原；因此失敗要重試，第一次請求也要短暫等待查詢完成。
const (
	limitProbeTimeout  = 20 * time.Second
	limitProbeMinRetry = 30 * time.Second
	limitProbeMaxRetry = 10 * time.Minute
	// limitProbePendingRetry 是模型尚未載入時的重查間隔，只適用於本機伺服器。
	limitProbePendingRetry = time.Second
)

// limitProbe 記錄一個 Provider 的目錄查詢狀態。
type limitProbe struct {
	// done 只在查詢進行中存在，完成時關閉；同時到達的 Run 共用同一次查詢。
	done     chan struct{}
	err      error
	failures int
	retryAt  time.Time
	// settled 代表目錄已成功回應；仍沒有容量就是上游不提供，不必再查。
	settled bool
}

// limitPender 由能分辨「尚未載入」與「不提供」的 adapter 選擇性實作。
type limitPender interface{ ModelLimitsPending() bool }

type limitProbes struct {
	mu     sync.Mutex
	values map[string]*limitProbe
}

// reset 讓替換後的 adapter 重新查詢；進行中的舊查詢只會更新自己的紀錄。
func (p *limitProbes) reset() {
	p.mu.Lock()
	p.values = nil
	p.mu.Unlock()
}

// forget 讓單一 Provider 重新查詢，其他 Provider 的結果不受影響。
func (p *limitProbes) forget(providerID string) {
	p.mu.Lock()
	delete(p.values, providerID)
	p.mu.Unlock()
}

func (p *limitProbes) lastError(providerID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if probe := p.values[providerID]; probe != nil {
		return probe.err
	}
	return nil
}

// probeLimits 啟動或沿用目錄查詢。已有結果或仍在退避期間時回傳 nil；recheck 代表已有結果也要再查。
func (r *Router) probeLimits(ctx context.Context, providerID string, recheck bool) <-chan struct{} {
	r.limits.mu.Lock()
	defer r.limits.mu.Unlock()
	probe := r.limits.values[providerID]
	if probe == nil {
		probe = &limitProbe{}
		if r.limits.values == nil {
			r.limits.values = map[string]*limitProbe{}
		}
		r.limits.values[providerID] = probe
	}
	if probe.done != nil {
		return probe.done
	}
	if probe.settled && !recheck || time.Now().Before(probe.retryAt) {
		return nil
	}
	done := make(chan struct{})
	probe.done = done
	go func() {
		probeCtx, cancel := context.WithTimeout(ctx, limitProbeTimeout)
		defer cancel()
		_, err := r.ListProviderModels(probeCtx, providerID)
		// 先讀取再鎖定：替換 Provider 時會依相反順序取得這兩個鎖。
		pending := err == nil && r.limitsPending(providerID)
		r.limits.mu.Lock()
		defer r.limits.mu.Unlock()
		probe.done, probe.err, probe.settled = nil, err, err == nil
		if pending {
			probe.settled, probe.failures, probe.retryAt = false, 0, time.Now().Add(limitProbePendingRetry)
		}
		if err != nil {
			// 第一次失敗後立即允許重試：啟動當下的網路最不穩定，而緊接著的 Run 就會用到容量。
			probe.retryAt = time.Now()
			if probe.failures > 0 {
				probe.retryAt = probe.retryAt.Add(min(limitProbeMinRetry<<min(probe.failures-1, 5), limitProbeMaxRetry))
			}
			probe.failures++
		}
		close(done)
	}()
	return done
}

func (r *Router) limitsPending(providerID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	pender, ok := r.providers[providerID].Model.(limitPender)
	return ok && pender.ModelLimitsPending()
}

// ResolveModelLimits 實作 ports.ModelLimitResolver。
func (r *Router) ResolveModelLimits(ctx context.Context, providerID, model string, wait time.Duration) {
	if r == nil {
		return
	}
	known := r.Capabilities(providerID, model)
	if known.ContextWindow > 0 && !known.LearnedWindow {
		return
	}
	r.mu.RLock()
	if providerID = strings.TrimSpace(providerID); providerID == "" {
		providerID = r.defaultID
	}
	_, listable := r.providers[providerID].Model.(modelLister)
	r.mu.RUnlock()
	if !listable {
		return
	}
	// 查詢由多個 Run 共用，不隨其中一個 Run 取消。
	done := r.probeLimits(context.WithoutCancel(ctx), providerID, known.LearnedWindow)
	if done == nil || wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
}
