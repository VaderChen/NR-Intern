package domain

// 使用者還原檔案時，各檔案的處理方式與結果。
const (
	FileRestoreWrite  = "restore" // 寫回原本的內容。
	FileRestoreRemove = "delete"  // 原本沒有這個檔案。

	FileRestoreReady       = "ready"
	FileRestoreChanged     = "changed"     // 工具寫入之後又被改過，需要另外同意才會覆寫。
	FileRestoreUnchanged   = "unchanged"   // 已經是原本的內容。
	FileRestoreUnavailable = "unavailable" // 沒有保存原本的內容，或不在目前的工作目錄。
	FileRestoreDone        = "done"
	FileRestoreFailed      = "failed"
)

// FileRestoreInput 要求把 RunID 起改動過的檔案還原到該 Run 之前。
type FileRestoreInput struct {
	SessionID string
	RunID     string
	// Roots 是目前允許寫入的目錄；還原不會碰到其他位置。
	Roots []string
	// Apply 為 false 時只回報會做什麼。
	Apply bool
	// IncludeChanged 連同工具寫入之後又被改過的檔案一起還原。
	IncludeChanged bool
}

// FileRestore 是還原的預覽或結果。
type FileRestore struct {
	RunID string `json:"run_id"`
	// RestoreID 只在實際還原後提供；以它作為 run_id 再還原一次，就會取消這次還原。
	RestoreID string            `json:"restore_id,omitempty"`
	Files     []FileRestoreItem `json:"files"`
}

type FileRestoreItem struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}
