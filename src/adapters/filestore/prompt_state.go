package filestore

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// PromptStateFile 與對話存放在同一個目錄，刪除對話時一併移除。
const PromptStateFile = "prompt-state.json"

var _ ports.PromptStateStore = (*SessionRepository)(nil)

func (r *SessionRepository) ReadPromptState(ctx context.Context, sessionID string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(directory, PromptStateFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: prompt state of session %q", domain.ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, fmt.Errorf("read prompt state: %w", err)
	}
	return data, nil
}

// WritePromptState 先寫暫存檔再取代，中途結束不會留下寫到一半的內容；不呼叫 fsync，斷電後內容不完整時由讀取端忽略。
func (r *SessionRepository) WritePromptState(ctx context.Context, sessionID string, data []byte) error {
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return err
	}
	// 與刪除對話共用同一把鎖，不會在刪除之後又寫回去。
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	if err := r.requireSession(ctx, sessionID); err != nil {
		return err
	}
	target := filepath.Join(directory, PromptStateFile)
	if err := os.WriteFile(target+".tmp", data, 0o600); err != nil {
		_ = os.Remove(target + ".tmp")
		return fmt.Errorf("write prompt state: %w", err)
	}
	if err := replaceFile(target+".tmp", target); err != nil {
		_ = os.Remove(target + ".tmp")
		return fmt.Errorf("replace prompt state: %w", err)
	}
	return nil
}
