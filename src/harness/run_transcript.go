package harness

import (
	"AgenticService/src/domain"
	"context"
	"slices"
)

// runTranscript 保留一個 Run 已讀過的對話訊息。transcript 只會往後附加，同一個 Run 的每一輪
// 只需要解碼上一輪之後新增的紀錄；長對話每輪重讀整份檔案，是後端最大的記憶體配置來源。
//
// 只由 Run 所在的 goroutine 使用，隨 Run 結束釋放。訊息原本就會在等待模型回覆期間保留在請求中，
// 因此不會提高記憶體峰值。
type runTranscript struct {
	sessionID string
	// through 是這份訊息的起點；壓縮後起點改變，必須重新載入。
	through  int64
	last     int64
	messages []sequencedMessage
	// shapedLimit 是 messages 內過長工具結果截短時採用的上限。
	shapedLimit int
	// compaction 是目前採用的壓縮紀錄；讀過之後，只有新增的紀錄裡出現另一筆才需要重讀。
	compaction compactionState
	loaded     bool
	// cleared 是最近一次移出舊工具結果的紀錄序號；在它之前實測的用量不再適用。
	cleared int64
	// window 不是 nil 時，組出的歷史放在同一塊記憶體，下一步會覆寫。
	window *messageBuffer
}

// messageBuffer 讓同一個 Run 的每一步重複使用同一塊記憶體。每一步都要複製整份歷史，長對話每次約數百 KB，
// 用完即丟會讓垃圾回收頻繁執行。內容只到下一步為止有效，因此只供 Run 迴圈內部使用；
// 送給模型的歷史由 runNotes.weave 另外複製。nil 代表每次另外配置。
type messageBuffer struct{ messages []domain.Message }

func (b *messageBuffer) take(size int) []domain.Message {
	if b == nil {
		return make([]domain.Message, 0, size)
	}
	if cap(b.messages) < size {
		b.messages = make([]domain.Message, 0, size+size/8+16)
	}
	return b.messages[:0]
}

// keep 記下這次使用的範圍，並清掉上一次多出來的部分，不延長舊內容的存活時間。
func (b *messageBuffer) keep(messages []domain.Message) []domain.Message {
	if b != nil {
		if used := len(messages); len(b.messages) > used {
			clear(b.messages[used:])
		}
		b.messages = messages
	}
	return messages
}

// compactionState 是最近一次壓縮的摘要、涵蓋到的序號，以及紀錄本身的序號。
type compactionState struct {
	summary           string
	through, sequence int64
}

type runTranscriptKey struct{}

func withRunTranscript(ctx context.Context) context.Context {
	return context.WithValue(ctx, runTranscriptKey{}, &runTranscript{})
}

// withReusedWindow 供 Run 迴圈使用：ContextWindow.Messages 在下一步開始後就不再讀取。
func withReusedWindow(ctx context.Context) context.Context {
	return context.WithValue(ctx, runTranscriptKey{}, &runTranscript{window: &messageBuffer{}})
}

func (m *ContextManager) windowMessages(ctx context.Context, messages []sequencedMessage) []domain.Message {
	kept, _ := ctx.Value(runTranscriptKey{}).(*runTranscript)
	if kept == nil || kept.window == nil {
		return sequencedToMessages(messages)
	}
	result := kept.window.take(len(messages))
	for index := range messages {
		result = append(result, messages[index].Message)
	}
	return kept.window.keep(result)
}

// conversation 回傳目前的壓縮紀錄與其後仍有效的訊息，限制與 historyMessages 相同。
func (m *ContextManager) conversation(ctx context.Context, sessionID string) (compactionState, []sequencedMessage, error) {
	kept, _ := ctx.Value(runTranscriptKey{}).(*runTranscript)
	if kept != nil && kept.loaded && kept.sessionID == sessionID {
		entries, err := m.Sessions.ListEntriesAfter(ctx, sessionID, kept.last)
		if err != nil {
			return compactionState{}, nil, err
		}
		if !slices.ContainsFunc(entries, func(entry domain.SessionEntry) bool { return entry.Type == domain.SessionEntryCompaction }) {
			messages := kept.add(entries)
			return kept.state(kept.compaction), messages, nil
		}
	}
	state, err := m.latestCompaction(ctx, sessionID)
	if err != nil {
		return compactionState{}, nil, err
	}
	loaded, err := m.loadHistory(ctx, sessionID, state.through)
	if err != nil {
		return compactionState{}, nil, err
	}
	loaded.compaction, loaded.loaded = state, true
	return loaded.state(state), loaded.messages, nil
}

// state 讓用量推估只採用最近一次縮短歷史之後的實測值。
func (kept *runTranscript) state(compaction compactionState) compactionState {
	compaction.sequence = max(compaction.sequence, kept.cleared)
	return compaction
}

// shapedConversation 與 conversation 相同，但過長的工具結果已截到 limit 字。Run 內保留的是截短後
// 的文字：之後每一輪沿用同一份，不必重做，原文也不再佔用記憶體。
func (m *ContextManager) shapedConversation(ctx context.Context, sessionID string, limit int) (compactionState, []sequencedMessage, error) {
	kept, _ := ctx.Value(runTranscriptKey{}).(*runTranscript)
	if kept != nil && kept.shapedLimit != limit {
		// 模型視窗改變會連帶改變上限；記憶體內已沒有原文，必須重新讀取。
		if slices.ContainsFunc(kept.messages, func(item sequencedMessage) bool { return item.Shaped }) {
			*kept = runTranscript{window: kept.window}
		}
	}
	state, messages, err := m.conversation(ctx, sessionID)
	if err != nil {
		return compactionState{}, nil, err
	}
	if kept != nil {
		kept.shapedLimit = limit
	}
	return state, shapeHistory(messages, limit), nil
}

func (kept *runTranscript) add(entries []domain.SessionEntry) []sequencedMessage {
	kept.messages = appendEntryMessages(kept.messages, entries, kept.through)
	for _, entry := range entries {
		if entry.Type == domain.SessionEntryToolResultsCleared {
			kept.cleared = entry.Sequence
		}
	}
	if len(entries) > 0 {
		kept.last = entries[len(entries)-1].Sequence
	}
	return kept.messages
}

// historyMessages 回傳 throughSequence 之後仍有效的訊息。呼叫端可替換整則訊息，不可改寫
// 訊息內的 map 與 slice，也不可在回傳的 slice 上附加。
func (m *ContextManager) historyMessages(ctx context.Context, sessionID string, throughSequence int64) ([]sequencedMessage, error) {
	kept, err := m.loadHistory(ctx, sessionID, throughSequence)
	if err != nil {
		return nil, err
	}
	return kept.messages, nil
}

func (m *ContextManager) loadHistory(ctx context.Context, sessionID string, throughSequence int64) (*runTranscript, error) {
	kept, _ := ctx.Value(runTranscriptKey{}).(*runTranscript)
	if kept == nil {
		kept = &runTranscript{}
	}
	if kept.sessionID != sessionID || kept.through != throughSequence || kept.last < throughSequence {
		*kept = runTranscript{window: kept.window, sessionID: sessionID, through: throughSequence, last: throughSequence}
	}
	// 只讀取上一次 compaction 之後的 entry：更早的內容已經在摘要裡，
	// 重新解碼它們（尤其是大型工具輸出）沒有任何用途。
	readCtx := ctx
	if len(kept.messages) == 0 {
		var err error
		if readCtx, err = m.withoutClearedContent(ctx, sessionID, kept.last); err != nil {
			return nil, err
		}
	}
	entries, err := m.Sessions.ListEntriesAfter(readCtx, sessionID, kept.last)
	if err != nil {
		return nil, err
	}
	kept.add(entries)
	return kept, nil
}
