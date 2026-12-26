package domain

// HistoryEntryType 判斷這類稽核紀錄是否影響送給模型的歷史。
func HistoryEntryType(entryType string) bool {
	switch entryType {
	case SessionEntryMessage, SessionEntryMessagesRetracted, SessionEntryCompaction, SessionEntryToolResultsCleared:
		return true
	default:
		return false
	}
}

// HistoryMetadata 是組成模型歷史時會讀取的訊息附帶資料。
//
// 工具另外附上的明細（MCP 的結構化結果、搜尋的逐筆命中等）與正文重複，解碼後的體積常超過正文，
// 而同一個 Run 會一直保留讀過的訊息。Harness 要從歷史讀取新的欄位時，必須先加入這裡。
type HistoryMetadata struct {
	Phase          any `json:"phase"`
	Internal       any `json:"internal"`
	ExecutionState any `json:"execution_state"`
	// Tools 是 find_tools 找到的工具名稱。
	Tools any `json:"tools"`
	// SourceResultID 與 Offset 是續讀工具結果時的來源與位置。
	SourceResultID any `json:"source_result_id"`
	Offset         any `json:"offset"`
}

// Map 只包含有值的欄位；沒有任何欄位時為 nil。
func (m HistoryMetadata) Map() map[string]any {
	var result map[string]any
	for _, field := range [...]struct {
		key   string
		value any
	}{{"phase", m.Phase}, {"internal", m.Internal}, {"execution_state", m.ExecutionState}, {"tools", m.Tools}, {"source_result_id", m.SourceResultID}, {"offset", m.Offset}} {
		if field.value == nil {
			continue
		}
		if result == nil {
			result = make(map[string]any, 4)
		}
		result[field.key] = field.value
	}
	return result
}

// ForHistory 回傳組成模型歷史所需的內容；無關的紀錄只保留序號與型別。
func (e SessionEntry) ForHistory() SessionEntry {
	if !HistoryEntryType(e.Type) {
		return SessionEntry{Sequence: e.Sequence, Type: e.Type}
	}
	if e.Message != nil {
		message, metadata := *e.Message, e.Message.Metadata
		message.Metadata = HistoryMetadata{
			Phase: metadata["phase"], Internal: metadata["internal"], ExecutionState: metadata["execution_state"],
			Tools: metadata["tools"], SourceResultID: metadata["source_result_id"], Offset: metadata["offset"],
		}.Map()
		e.Message = &message
	}
	return e
}
