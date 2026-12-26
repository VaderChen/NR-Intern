package domain

// ConversationEntryType 判斷這類稽核紀錄是否用於顯示對話。
func ConversationEntryType(entryType string) bool {
	switch entryType {
	case SessionEntryOperationStarted, SessionEntryOperationFinished, SessionEntryMessage, SessionEntryMessagesRetracted:
		return true
	default:
		return false
	}
}

// ForConversation 回傳顯示對話所需的內容；與畫面無關的紀錄回傳 false。
//
// 工具結果只保留「產出了哪些檔案」，工具呼叫只保留 ID 與名稱，續接狀態不送出。
// 這些內容佔了長對話絕大部分體積，畫面卻從不使用；需要全文時仍可讀取完整稽核紀錄。
func (e SessionEntry) ForConversation() (SessionEntry, bool) {
	if !ConversationEntryType(e.Type) {
		return SessionEntry{}, false
	}
	if e.Type != SessionEntryMessage {
		return e, true
	}
	if e.Message == nil {
		return SessionEntry{}, false
	}
	message := *e.Message
	message.Continuation = nil
	if message.Role == "tool" {
		produced, ok := message.Metadata["produced_paths"]
		if !ok || message.IsError {
			return SessionEntry{}, false
		}
		message.Content = ""
		message.Metadata = map[string]any{"produced_paths": produced}
	}
	if len(message.ToolCalls) > 0 {
		calls := make([]ToolCall, len(message.ToolCalls))
		for index, call := range message.ToolCalls {
			calls[index] = ToolCall{ID: call.ID, Name: call.Name}
		}
		message.ToolCalls = calls
	}
	e.Message = &message
	return e, true
}

// ConversationEntries 依 ForConversation 篩選整頁紀錄，順序不變。
func ConversationEntries(entries []SessionEntry) []SessionEntry {
	result := []SessionEntry{}
	for _, entry := range entries {
		if value, ok := entry.ForConversation(); ok {
			result = append(result, value)
		}
	}
	return result
}
