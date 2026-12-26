package ports

import (
	"AgenticService/src/domain"
	"context"
)

// FileHistory 保存工具改動檔案之前的內容，供使用者還原。
type FileHistory interface {
	// BeforeWrite 在替換檔案之前呼叫，next 是即將寫入的內容。保存失敗不應阻止寫入，由呼叫端記錄。
	BeforeWrite(ctx context.Context, sessionID, runID, path string, next []byte) error
	// Restore 預覽或執行還原，見 domain.FileRestoreInput。沒有紀錄時回傳 domain.ErrNotFound。
	Restore(ctx context.Context, input domain.FileRestoreInput) (domain.FileRestore, error)
	// TakeRestored 回傳上次呼叫之後由使用者還原的檔案；同一次還原只回報一次。
	TakeRestored(ctx context.Context, sessionID string) ([]string, error)
}
