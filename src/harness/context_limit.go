package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"time"
)

// modelLimitWait 是 Run 開始前等待模型目錄的上限；一般在數百毫秒內完成。
const modelLimitWait = 5 * time.Second

// modelLimitRefreshWait 是 Run 執行中重新查詢的等待上限。
const modelLimitRefreshWait = time.Second

type contextLimitKey struct{}
type contextLimitObservation struct {
	provider, model string
	limit           int
}

type rejectedInputKey struct{}

// rejectedInput 記下上一次請求被上游以內容過長拒絕時的容量，以及當時採用的預算。
type rejectedInput struct{ limit, budget int }

// withRejectedInput 只用於緊接著的那一次重試。
func withRejectedInput(ctx context.Context, rejected rejectedInput) context.Context {
	if rejected.limit <= 0 {
		return ctx
	}
	return context.WithValue(ctx, rejectedInputKey{}, rejected)
}

// rejectedTokens 回傳已知的實際輸入下限。拒絕沒有讓預算縮小，代表容量早就知道、是估算偏低；
// 只憑估算會再組出相同的請求，因此以上游的容量為準，一定會壓縮。
func rejectedTokens(ctx context.Context, budget int) int {
	if rejected, ok := ctx.Value(rejectedInputKey{}).(rejectedInput); ok && budget >= rejected.budget {
		return rejected.limit
	}
	return 0
}

func observedContextLimit(ctx context.Context, session domain.Session) int {
	value, _ := ctx.Value(contextLimitKey{}).(contextLimitObservation)
	if value.provider != session.ProviderID || value.model != session.Model {
		return 0
	}
	return value.limit
}

// withKnownLimit 在容量未知時補上可用的依據，避免以後備預算壓縮既有對話：壓縮無法還原，
// 工具與流程提示也會改用小視窗版本，整份提示快取隨之失效。
//
// 依序採用：目前已知的容量、同一對話上次以相同模型執行時確認過的容量、等待目錄查詢的結果。
// 都沒有時維持後備預算。
func (m *ContextManager) withKnownLimit(ctx context.Context, session domain.Session) context.Context {
	if m == nil || m.Capabilities == nil {
		return ctx
	}
	resolver, resolvable := m.Capabilities.(ports.ModelLimitResolver)
	if declared := m.Capabilities.Capabilities(session.ProviderID, session.Model); declared.ContextWindow > 0 {
		if declared.LearnedWindow && resolvable {
			resolver.ResolveModelLimits(ctx, session.ProviderID, session.Model, modelLimitRefreshWait)
		}
		return ctx
	}
	remembered := m.rememberedLimit(ctx, session)
	if resolvable {
		wait := modelLimitWait
		if remembered > 0 {
			wait = 0
		}
		resolver.ResolveModelLimits(ctx, session.ProviderID, session.Model, wait)
	}
	if remembered <= 0 || m.declaredWindow(session) > 0 {
		m.recallAcceptedInput(ctx, session)
		return ctx
	}
	return context.WithValue(ctx, contextLimitKey{}, contextLimitObservation{provider: session.ProviderID, model: session.Model, limit: remembered})
}

// refreshLimit 在 Run 執行中補查容量。本機伺服器在第一次請求時才載入模型，之後才查得到視窗；
// 早一點取得就不必以後備預算壓縮。已知容量，或目錄確定不提供時立即返回。
func (m *ContextManager) refreshLimit(ctx context.Context, session domain.Session) {
	if m == nil || m.Capabilities == nil || m.knownWindow(ctx, session) > 0 {
		return
	}
	if resolver, ok := m.Capabilities.(ports.ModelLimitResolver); ok {
		resolver.ResolveModelLimits(ctx, session.ProviderID, session.Model, modelLimitRefreshWait)
	}
}

func (m *ContextManager) declaredWindow(session domain.Session) int {
	return m.Capabilities.Capabilities(session.ProviderID, session.Model).ContextWindow
}

// knownWindow 是目前採用的容量，寫入 operation_started 供下次重新啟動後沿用；0 代表未知。
func (m *ContextManager) knownWindow(ctx context.Context, session domain.Session) int {
	if m == nil || m.Capabilities == nil {
		return 0
	}
	if window := m.declaredWindow(session); window > 0 {
		return window
	}
	return observedContextLimit(ctx, session)
}

func (m *ContextManager) rememberedLimit(ctx context.Context, session domain.Session) int {
	entry, ok := m.lastOperation(ctx, session)
	if !ok {
		return 0
	}
	return int(int64Value(entry.Data["context_window"]))
}

// lastOperation 回傳這段對話上一個 Run 的開始紀錄；不是以相同模型執行時沒有參考價值。
func (m *ContextManager) lastOperation(ctx context.Context, session domain.Session) (domain.SessionEntry, bool) {
	if m.Sessions == nil {
		return domain.SessionEntry{}, false
	}
	entry, err := m.Sessions.LatestEntryOfType(ctx, session.ID, domain.SessionEntryOperationStarted)
	if err != nil {
		return domain.SessionEntry{}, false
	}
	provider, _ := entry.Data["provider_id"].(string)
	model, _ := entry.Data["model"].(string)
	return entry, provider == session.ProviderID && model == session.Model
}

func (m *ContextManager) smallContext(ctx context.Context, session domain.Session) bool {
	limit := observedContextLimit(ctx, session)
	if limit == 0 && m != nil && m.Capabilities != nil {
		if limit = m.Capabilities.Capabilities(session.ProviderID, session.Model).ContextWindow; limit == 0 {
			limit = m.assumedWindow(session)
		}
	}
	return (limit > 0 || (m != nil && m.Capabilities != nil)) && limit <= unknownWindowBudget
}
