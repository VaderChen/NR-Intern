package ports

import (
	"AgenticService/src/domain"
	"context"
	"time"
)

type ModelEventSink func(domain.ModelEvent) error

// Model 隔離各家 Provider 與 Harness。Harness 只接收文字、ToolCall 與使用量，
// 不知道底層使用原生 function calling 或文字協定。
type Model interface {
	Stream(context.Context, domain.ModelRequest, ModelEventSink) (domain.ModelResponse, error)
}

// ProviderUsageSource 由能取得上游配額視窗的 adapter 實作。
// 沒有用量資料時回傳 Available=false，不以猜測值取代。
type ProviderUsageSource interface {
	ProviderUsage() domain.ProviderUsage
}

// ProviderRateLimitResetter 由支援「用量上限重置」的 adapter 實作。
//
// 兌換會消耗帳號層級的有限額度且不可還原，所以只在使用者明確要求時呼叫，
// 絕不放進任何自動排程。
type ProviderRateLimitResetter interface {
	// creditID 空白時由 adapter 自行挑最早到期的一筆。
	ConsumeRateLimitReset(ctx context.Context, idempotencyKey, creditID string) (domain.ProviderResetResult, error)
}

// ProviderUsageRefresher 由能主動查詢上游配額的 adapter 實作。
// 實作不得用會消耗模型額度的推理請求模擬用量查詢。
type ProviderUsageRefresher interface {
	RefreshProviderUsage(context.Context) error
}

// ModelCatalog 回報特定 provider/model 的宣告限制，讓 context 預算依實際使用的模型計算。
// Workspace、Session 與 Run 三層都可以覆寫 model，因此預算不能綁在單一全域設定值。
type ModelCatalog interface {
	Capabilities(providerID, model string) domain.ModelCapabilities
}

// ModelLimitResolver 由能查詢模型目錄的 ModelCatalog 選擇性實作。
type ModelLimitResolver interface {
	// ResolveModelLimits 在容量未知時啟動或沿用進行中的目錄查詢，最多等待 wait；
	// 逾時或失敗不是錯誤，呼叫端以 Capabilities 取得目前已知的結果。
	ResolveModelLimits(ctx context.Context, providerID, model string, wait time.Duration)
}

// ProviderCatalog 是可路由多種 Provider adapter 的 Model；Harness 仍只依賴 Model。
// 新 Provider 類型只需在 bootstrap 工廠註冊 adapter，不需修改 Workspace 或 Harness。
type ProviderCatalog interface {
	Model
	ModelCatalog
	DefaultProviderID() string
	HasProvider(string) bool
	ListProviders() []domain.ProviderDescriptor
}
