package ports

import (
	"AgenticService/src/domain"
	"context"
)

type RunRepository interface {
	Save(context.Context, domain.Run) error
	Get(context.Context, string) (domain.Run, error)
	List(context.Context, string) ([]domain.Run, error)
	FindByIdempotencyKey(context.Context, string, string) (domain.Run, error)
}

// SessionRunUsageReader 讓明細有保留期限的儲存仍可提供完整用量；不要求其他
// Repository 為了相容而偽造歷史資料。
type SessionRunUsageReader interface {
	ListSessionRunUsage(context.Context, string) ([]domain.RunUsage, error)
}

// RunUsageBySessionReader 一次取得所有對話的用量，每個對話的順序與 ListSessionRunUsage 相同。
// 列出對話時逐一查詢，會讓耗費隨「對話數 × Run 數」增加。
type RunUsageBySessionReader interface {
	ListRunUsageBySession(context.Context) (map[string][]domain.RunUsage, error)
}

// RunStateLister 列出 Run 的狀態、用量與時間，順序與 List 相同，但不含提問與結果全文。已結束 Run 的全文可能
// 只存在檔案裡，不需要時不必讀取。結果不可再交給 Save。
type RunStateLister interface {
	ListStates(ctx context.Context, sessionID string) ([]domain.Run, error)
}

// RunStatusLister 只列出指定狀態的完整 Run，不讀取其他 Run 的全文。
type RunStatusLister interface {
	ListByStatus(ctx context.Context, sessionID string, statuses []domain.RunStatus) ([]domain.Run, error)
}

type SessionRunDeleter interface {
	DeleteSession(context.Context, string) ([]string, error)
}

// RunRetentionGuard 區分「已寫終態」與「執行緒已完成收尾」。
type RunRetentionGuard interface {
	ProtectRun(string)
	ReleaseRun(string)
}
