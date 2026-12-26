package ports

import (
	"AgenticService/src/domain"
	"context"
)

// RunEventRepository 是 Run 事件的 durable log。
// Append 必須拒絕同一 Run 不連續或重複的 sequence。
type RunEventRepository interface {
	Append(context.Context, domain.Event) error
	List(context.Context, string, int64) ([]domain.Event, error)
}

// RunEventPager 讓呼叫端不必載入整份事件：重播長任務時分頁讀取，只需要末筆時直接讀檔尾。
type RunEventPager interface {
	// ListPage 最多回傳 limit 筆；more 表示後面還有已寫入的事件。
	ListPage(ctx context.Context, runID string, afterSequence int64, limit int) (events []domain.Event, more bool, err error)
	// Last 回傳末筆事件，不驗證前面的內容。沒有事件或尾端不完整時 found 為 false，
	// 此時應改用 List 完整驗證與修復。
	Last(ctx context.Context, runID string) (event domain.Event, found bool, err error)
}

// RunEventRecorder 回傳未解碼的事件，供即時串流直接轉送。分頁與修復規則與 RunEventPager 相同。
type RunEventRecorder interface {
	ListRecords(ctx context.Context, runID string, afterSequence int64, limit int) (records []domain.EventRecord, more bool, err error)
}

// RunEventLister 列出仍有事件檔的 Run。
type RunEventLister interface {
	ListRunIDs() ([]string, error)
}

type RunEventDeleter interface {
	Delete(string) error
}

// SessionEventDeleter 從事件本身辨識歸屬，包含 Run 明細已淘汰的事件。
type SessionEventDeleter interface {
	DeleteSession(context.Context, string) error
}
