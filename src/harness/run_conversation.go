package harness

import (
	"AgenticService/src/domain"
	"slices"
)

// runConversation 是一個 Run 結束時、不在 transcript 裡但已經送給模型的內容。下一個 Run
// 沿用它們，請求的開頭才會與上一次完全相同。
type runConversation struct {
	notes   *runNotes
	opening openingRequest
	cache   promptCacheEvidence
	// inputTokens 是最後一次請求的輸入量，也就是開頭改變時要重新計算的量。
	inputTokens int
	// listed 是提示開頭的工具名稱；之後才公開的工具以註記提供，見 text_catalog.go 與 added_tools.go。
	listed []string
	// scope 是提示開頭的目錄範圍；之後的改變以註記說明，見 runNotes.keepScope。
	scope string
	// volatile 代表對話屬於記憶體隔離專案，任何內容都不能寫到磁碟。
	volatile bool
}

func (c runConversation) resume() (*runNotes, openingRequest) {
	if c.notes == nil {
		return &runNotes{}, c.opening
	}
	return c.notes.nextRun(), c.opening
}

// openingRequest 是原訊息已被壓縮、改放在保留內容最前面的使用者要求（見 fitHistory）。
// 之後的 Run 仍保留它：保留內容是針對它的進度，少了它也會讓整段歷史無法命中快取。
type openingRequest struct {
	message domain.Message
	// before 是緊接在後的訊息。它不再排第一時，代表歷史已被壓縮、裁切或收回。
	before string
}

// keep 記下 fitHistory 放回的要求，或把先前 Run 的要求放回原位。stored 是裁切前的歷史。
func (o *openingRequest) keep(history, stored []domain.Message, limit int) []domain.Message {
	if len(history) == 0 {
		*o = openingRequest{}
		return history
	}
	first := history[0]
	if len(history) > 1 && !slices.ContainsFunc(stored, func(message domain.Message) bool { return message.ID == first.ID }) {
		*o = openingRequest{message: first, before: noteAnchor(history[1])}
		return history
	}
	if o.before == "" || o.before != noteAnchor(first) ||
		(limit > 0 && historyCharacters(history)+historyCharacters([]domain.Message{o.message}) > limit) {
		*o = openingRequest{}
		return history
	}
	return append([]domain.Message{o.message}, history...)
}
