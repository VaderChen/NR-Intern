package ports

import (
	"AgenticService/src/domain"
	"context"
)

type SessionRepository interface {
	Create(context.Context, string, domain.CreateSessionInput) (domain.Session, error)
	List(context.Context, string) ([]domain.Session, error)
	Get(context.Context, string) (domain.Session, error)
	Update(context.Context, domain.Session) error
	Delete(context.Context, string) error
	AppendEntry(context.Context, string, domain.SessionEntry) (domain.SessionEntry, error)
	ListEntries(context.Context, string) ([]domain.SessionEntry, error)
	ListMessages(context.Context, string) ([]domain.Message, error)
	// ListRecentMessages 只取尾端最多 limit 則訊息。
	//
	// 「最近幾則使用者說了什麼」不該讓整份 transcript 解碼一遍；
	// 撤回記錄無法在局部範圍內正確解讀時，實作應退回完整掃描而不是回傳近似值。
	ListRecentMessages(context.Context, string, int) ([]domain.Message, error)

	// ListEntriesAfter 只回傳序號大於 afterSequence 的 entry。
	// 每個 turn 都重新解析整份 transcript 會讓長 session 變成 O(N²)，
	// 而被丟棄的多半是體積最大的工具輸出。
	//
	// 用途是組成模型歷史，內容只保證包含 domain.SessionEntry.ForHistory 保留的部分；
	// 需要完整稽核紀錄時使用 ListEntriesPage。
	ListEntriesAfter(context.Context, string, int64) ([]domain.SessionEntry, error)
	// LatestEntryOfType 回傳指定型別中序號最大的 entry，找不到時回傳 ErrNotFound。
	LatestEntryOfType(context.Context, string, string) (domain.SessionEntry, error)
	// ListEntriesPage 從 afterSequence 之後最多取 limit 筆，並回報後面是否還有。
	//
	// 與 ListEntries 分開是因為分頁必須在儲存層生效：先全部載入再切一頁，
	// 等於每翻一頁就把整份 transcript 重讀一次，頁數與單頁成本都隨長度成長。
	ListEntriesPage(context.Context, string, int64, int) ([]domain.SessionEntry, bool, error)
}

// ConversationEntryReader 是 SessionRepository 的選用能力：與 ListEntriesPage 讀取相同範圍，
// 但只解碼 domain.SessionEntry.ForConversation 保留的內容。limit 限制讀取的紀錄數，
// 回傳的筆數可能較少，因此另外回傳讀到的最後序號。
type ConversationEntryReader interface {
	ListConversationPage(ctx context.Context, sessionID string, afterSequence int64, limit int) (entries []domain.SessionEntry, last int64, hasMore bool, err error)
}

// UserMessageVisitor 是 SessionRepository 的選用能力：由新到舊走訪仍屬於對話的使用者訊息，
// visit 回傳 false 時停止，不解碼其間的模型回覆與工具輸出。
type UserMessageVisitor interface {
	VisitUserMessages(ctx context.Context, sessionID string, visit func(domain.Message) bool) error
}

// SessionEntryBatchAppender 是 SessionRepository 的選用能力：依序附加多筆 entry，
// 只等待一次落盤。成功返回時必須全部落盤；回報 ErrInvalidInput 時不得留下任何一筆，
// 呼叫端才能安全地改為逐筆附加。
type SessionEntryBatchAppender interface {
	AppendEntries(context.Context, string, []domain.SessionEntry) ([]domain.SessionEntry, error)
}

// SessionForker 由能夠複製對話的儲存實作。
type SessionForker interface {
	// Fork 以來源對話的內容建立新的對話：包含 messageID 所在的那次工作與更早的紀錄（空字串代表全部），
	// 以及對話專屬資料夾中的檔案。來源不受影響；中途失敗時不留下新的對話。
	Fork(ctx context.Context, sourceID, messageID string, input domain.CreateSessionInput) (domain.Session, error)
}

// PromptStateStore 保存與對話一起存放的提示狀態：不屬於對話內容，遺失只會少一次提示快取命中，
// 因此不必等待落盤，也不進入備份。對話刪除時一併刪除。
type PromptStateStore interface {
	// ReadPromptState 沒有紀錄時回傳 domain.ErrNotFound。
	ReadPromptState(ctx context.Context, sessionID string) ([]byte, error)
	// WritePromptState 取代先前的紀錄；對話已不存在時不寫入，回傳 domain.ErrNotFound。
	WritePromptState(ctx context.Context, sessionID string, data []byte) error
}
