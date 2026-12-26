package application

import (
	"context"
	"errors"

	"AgenticService/src/domain"
	"AgenticService/src/ports"
)

// RunEventRetention 是保留事件檔的 run 數量，依建立時間由新到舊計算。
//
// 事件檔只有一個讀取路徑：重連進行中的 run 時用 Last-Event-ID 補回漏掉的事件。
// Run 結束、transcript 寫完之後就沒有人再讀它，但單檔可以到好幾 MB。因此保留
// 期比 run 紀錄短得多——留最近幾十筆已經遠超過任何重連情境需要的範圍。
const RunEventRetention = 50

// PruneRunEvents 在刪除當下核對生命週期。終態可能只是「已接受取消」，
// active 執行緒仍可能收尾；同時鎖住新 Run 准入，避免把新檔案誤當孤兒。
func (s *Service) PruneRunEvents(ctx context.Context, runID string) (bool, error) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	_, active := s.active[runID]
	s.mu.Unlock()
	if active {
		return false, nil
	}
	run, err := s.runs.Get(ctx, runID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return false, err
	}
	if err == nil && !terminalRun(run.Status) {
		return false, nil
	}
	store, ok := s.events.(ports.RunEventDeleter)
	if !ok {
		return false, nil
	}
	lock := s.eventLock(runID)
	lock.Lock()
	defer lock.Unlock()
	if err := store.Delete(runID); err != nil {
		return false, err
	}
	s.eventSequences.Delete(runID)
	return true, nil
}
