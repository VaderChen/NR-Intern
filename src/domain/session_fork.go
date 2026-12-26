package domain

// SessionMetadataForkedFrom 是後端保留的 Session metadata 欄位，內容為 SessionOrigin。
const SessionMetadataForkedFrom = "forked_from"

// ForkSessionInput 描述要從哪裡建立對話分支。
type ForkSessionInput struct {
	// MessageID 所在的那次工作與更早的內容會帶到新的對話；空字串代表整段對話。
	MessageID string `json:"message_id,omitempty"`
	Title     string `json:"title,omitempty"`
}

// SessionOrigin 記錄對話分支的來源。
type SessionOrigin struct {
	SessionID string `json:"session_id"`
	MessageID string `json:"message_id,omitempty"`
	// WorkspaceRoots 是對話內容提到、但屬於來源對話的工作資料夾；檔案已複製到這個對話自己的資料夾。
	WorkspaceRoots []string `json:"workspace_roots,omitempty"`
}
