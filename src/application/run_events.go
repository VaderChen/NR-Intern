package application

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var errMissingTerminalEvent = errors.New("terminal event requires reconciliation")

// ReadRunEventBatch 與終態提交共用事件鎖，避免取完舊事件後看到新終態而漏送尾筆。
// Run 已落盤但終止事件先前寫入失敗時，僅補事件，不重新執行工作。
//
// 一次最多回傳 runEventPageSize 筆；more 為 true 時後面還有已寫入的事件，呼叫端應立即
// 繼續讀取，不可等待通知，也不可因 Run 已結束而停止。
func (s *Service) ReadRunEventBatch(ctx context.Context, runID string, afterSequence int64) (domain.Run, []domain.Event, bool, error) {
	return readReconciledEvents(ctx, s, runID, afterSequence, s.listRunEventPage, eventIdentity)
}

// ReadRunEventRecords 與 ReadRunEventBatch 相同，但事件保持寫入時的 JSON，供即時串流直接轉送。
func (s *Service) ReadRunEventRecords(ctx context.Context, runID string, afterSequence int64) (domain.Run, []domain.EventRecord, bool, error) {
	return readReconciledEvents(ctx, s, runID, afterSequence, s.listRunEventRecords, func(record domain.EventRecord) (int64, string) { return record.Sequence, record.Type })
}

func eventIdentity(event domain.Event) (int64, string) { return event.Sequence, event.Type }

type eventPage[T any] func(ctx context.Context, runID string, afterSequence int64) (events []T, more bool, err error)

func readReconciledEvents[T any](ctx context.Context, s *Service, runID string, afterSequence int64, page eventPage[T], identity func(T) (int64, string)) (domain.Run, []T, bool, error) {
	run, events, more, err := readRunEvents(ctx, s, runID, afterSequence, false, page, identity)
	if !errors.Is(err, errMissingTerminalEvent) {
		return run, events, more, err
	}
	// 補寫才取得准入／刪除鎖；正常重播不序列化不同 Run 的磁碟讀取。
	// 必須先釋放事件鎖，再依 startMu → eventLock 的順序重讀，避免刪除後重建事件。
	s.startMu.Lock()
	defer s.startMu.Unlock()
	return readRunEvents(ctx, s, runID, afterSequence, true, page, identity)
}

func (s *Service) readRunEventBatch(ctx context.Context, runID string, afterSequence int64, repair bool) (domain.Run, []domain.Event, bool, error) {
	return readRunEvents(ctx, s, runID, afterSequence, repair, s.listRunEventPage, eventIdentity)
}

func readRunEvents[T any](ctx context.Context, s *Service, runID string, afterSequence int64, repair bool, page eventPage[T], identity func(T) (int64, string)) (domain.Run, []T, bool, error) {
	runID = strings.TrimSpace(runID)
	if afterSequence < 0 {
		return domain.Run{}, nil, false, fmt.Errorf("%w: after_sequence cannot be negative", domain.ErrInvalidInput)
	}
	lock := s.eventLock(runID)
	lock.Lock()
	defer lock.Unlock()
	if err := ctx.Err(); err != nil {
		return domain.Run{}, nil, false, err
	}
	run, err := s.runs.Get(ctx, runID)
	if err != nil {
		return domain.Run{}, nil, false, err
	}
	events, more, err := page(ctx, runID, afterSequence)
	if err != nil || more || !terminalRun(run.Status) {
		return run, events, more, err
	}
	var sequence int64
	var lastType string
	if len(events) > 0 {
		sequence, lastType = identity(events[len(events)-1])
	} else {
		// 重連的 cursor 可能已涵蓋終止事件，因此另外核對末筆。
		last, err := s.lastRunEvent(ctx, runID)
		if err != nil {
			return run, nil, false, err
		}
		sequence, lastType = eventIdentity(last)
	}
	if terminalEvent(lastType) {
		if lastType != "run."+string(run.Status) {
			return run, nil, false, fmt.Errorf("%w: run status and terminal event disagree", domain.ErrConflict)
		}
		s.eventSequences.Store(runID, sequence)
		return run, events, false, nil
	}
	if !repair {
		return run, events, false, errMissingTerminalEvent
	}
	// 末筆來自磁碟實況，不能因先前 Sync 失敗而沿用較舊／較新的快取序號。
	s.eventSequences.Store(runID, sequence)
	if err := s.appendEventLocked(run, &sequence, "run."+string(run.Status), terminalRunPayload(run)); err != nil {
		return run, nil, false, err
	}
	events, more, err = page(ctx, runID, afterSequence)
	return run, events, more, err
}

// runEventPageSize 限制重播時同時存在記憶體的事件數；長任務可累積數萬筆。
const runEventPageSize = 256

func (s *Service) listRunEventPage(ctx context.Context, runID string, afterSequence int64) ([]domain.Event, bool, error) {
	if pager, ok := s.events.(ports.RunEventPager); ok {
		return pager.ListPage(ctx, runID, afterSequence, runEventPageSize)
	}
	events, err := s.events.List(ctx, runID, afterSequence)
	return events, false, err
}

// listRunEventRecords 在儲存層不提供原始內容時，改由解碼後的事件重新編碼。
func (s *Service) listRunEventRecords(ctx context.Context, runID string, afterSequence int64) ([]domain.EventRecord, bool, error) {
	if recorder, ok := s.events.(ports.RunEventRecorder); ok {
		return recorder.ListRecords(ctx, runID, afterSequence, runEventPageSize)
	}
	events, more, err := s.listRunEventPage(ctx, runID, afterSequence)
	if err != nil {
		return nil, false, err
	}
	records := make([]domain.EventRecord, len(events))
	for index, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return nil, false, err
		}
		records[index] = domain.EventRecord{Sequence: event.Sequence, Type: event.Type, Data: data}
	}
	return records, more, nil
}

// lastRunEvent 回傳末筆事件，沒有事件時為零值。檔尾不完整時才完整讀取，由 List 驗證與修復。
func (s *Service) lastRunEvent(ctx context.Context, runID string) (domain.Event, error) {
	if pager, ok := s.events.(ports.RunEventPager); ok {
		if event, found, err := pager.Last(ctx, runID); err == nil && found {
			return event, nil
		}
	}
	events, err := s.events.List(ctx, runID, 0)
	if err != nil || len(events) == 0 {
		return domain.Event{}, err
	}
	return events[len(events)-1], nil
}

func terminalRunPayload(run domain.Run) map[string]any {
	payload := map[string]any{"status": run.Status}
	if run.Result != nil {
		payload["result"] = *run.Result
	}
	if run.Usage != nil {
		payload["usage"] = *run.Usage
	}
	if run.Error != nil {
		payload["error"] = run.Error
	}
	return payload
}
