package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"sync"
)

const (
	turnStatusToolsCompleted = "tool_calls_completed"
	turnStatusCompleted      = "completed"
)

// heldRecords 暫存「緊接著必定還有另一筆寫入」的稽核標記，與下一筆合併成一次寫入、一次落盤。
//
// 只用於標記與下一筆之間沒有副作用、也不等待外部的地方：操作開始與使用者訊息之間、回合結束與下一回合
// 開始（或操作完成）之間、回合開始與送出模型請求之間，以及工具開始與派送意圖之間。順序不變；派送意圖、模型回覆與工具結果仍在各自的動作之前或回報成功之前落盤。
// 只讀取本機資料的工具（localReadTool）沒有副作用，派送意圖與結果一起寫入；平行讀取多個檔案時不必逐一等待。
// 這不影響復原：模型回覆已先落盤，其中沒有結果的呼叫一律視為未確認。
// 程序在兩者之間中止時（包括使用者正好在此暫停 Run）少掉的只有這個標記，與原本在寫入它之前中止相同。
type heldRecords struct {
	mu      sync.Mutex
	entries []domain.SessionEntry
}

type heldRecordsKey struct{}

// localReadTool 判斷工具是否只讀取本機資料，且不會長時間等待。MCP 的唯讀屬性由遠端宣告，不適用。
func localReadTool(definition domain.ToolDefinition) bool {
	if !definition.ReadOnly || isMCPToolName(definition.Name) {
		return false
	}
	switch definition.Category {
	case "files", "documents", "memory", "context":
		return true
	}
	return false
}

func withHeldRecords(ctx context.Context) context.Context {
	return context.WithValue(ctx, heldRecordsKey{}, &heldRecords{})
}

// holdRecord 暫存紀錄；不在 Run 之內時回傳 false，由呼叫端直接寫入。
func holdRecord(ctx context.Context, entries ...domain.SessionEntry) bool {
	held, _ := ctx.Value(heldRecordsKey{}).(*heldRecords)
	if held == nil {
		return false
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	held.entries = append(held.entries, entries...)
	return true
}

func takeHeldRecords(ctx context.Context) []domain.SessionEntry {
	held, _ := ctx.Value(heldRecordsKey{}).(*heldRecords)
	if held == nil {
		return nil
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	entries := held.entries
	held.entries = nil
	return entries
}

// streamWithMarkers 送出模型請求，同時寫入暫存的回合標記並等待落盤；兩者都完成才返回。
//
// 外接磁碟的一次落盤可能要數十毫秒，而標記只供稽核，請求不必等它。模型回覆、派送意圖與工具結果都在這之後才寫入，
// 因此紀錄的順序不變，任何副作用之前的紀錄也都已落盤。標記寫不進去代表對話無法繼續保存，立即取消請求。
func (r *Runner) streamWithMarkers(ctx context.Context, request domain.ModelRequest, sink ports.ModelEventSink) (response domain.ModelResponse, markerErr, err error) {
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	written := make(chan error, 1)
	go func() {
		// 使用者此時取消 Run，標記仍要寫入：它們描述的是已經發生的事。
		markerCtx, stop := persistContext(ctx)
		defer stop()
		markerErr := flushHeldRecords(markerCtx, r.Sessions, request.SessionID)
		if markerErr != nil {
			cancel()
		}
		written <- markerErr
	}()
	// 模型轉接層發生 panic 時也要等標記寫完，收尾的紀錄才不會排到前面。
	defer func() { markerErr = <-written }()
	response, err = streamWithBudget(requestCtx, r.Model, request, sink, r.Context.counter())
	return response, nil, err
}

func flushHeldRecords(ctx context.Context, repository ports.SessionRepository, sessionID string) error {
	if repository == nil {
		return nil
	}
	return appendEntries(ctx, repository, sessionID, nil, 1)
}

// appendEntry 寫入一筆，並帶上暫存的標記。
func appendEntry(ctx context.Context, repository ports.SessionRepository, sessionID string, entry domain.SessionEntry) (domain.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return domain.SessionEntry{}, err // 暫存的標記留給取消後的收尾寫入。
	}
	held := takeHeldRecords(ctx)
	if len(held) == 0 {
		return repository.AppendEntry(ctx, sessionID, entry)
	}
	if batch, ok := repository.(ports.SessionEntryBatchAppender); ok {
		saved, err := batch.AppendEntries(ctx, sessionID, append(held, entry))
		if err == nil && len(saved) > 0 {
			return saved[len(saved)-1], nil
		}
		if !errors.Is(err, domain.ErrInvalidInput) {
			return domain.SessionEntry{}, err
		}
	}
	for _, previous := range held {
		if _, err := repository.AppendEntry(ctx, sessionID, previous); err != nil {
			return domain.SessionEntry{}, err
		}
	}
	return repository.AppendEntry(ctx, sessionID, entry)
}
