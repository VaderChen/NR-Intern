package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"strings"
	"sync"
	"time"
)

const (
	// deltaBatchInterval 內連續到達的片段合併成一筆事件；約每秒 12 次更新，畫面仍然連續。
	// 介面重新排版與重繪的成本幾乎與更新次數成正比，遠高於後端編碼與寫檔。
	deltaBatchInterval = 80 * time.Millisecond
	// deltaBatchIdle 是上游停頓時，累積的片段最久等待多久。持續輸出時由後面的片段順便送出，不靠計時器。
	deltaBatchIdle = 200 * time.Millisecond
	// deltaBatchBytes 讓大量文字不必等到時間到。
	deltaBatchBytes = 4096
)

// deltaBatcher 合併連續的串流片段。每筆事件都要編碼、寫檔並喚醒訂閱者，而上游每秒可能送出
// 上百個只有幾個字的片段。閒置後的第一個片段立即送出，不影響首字時間；其他事件送出前
// 先送完累積的片段，內容與順序不變。
//
// 模型輸出期間，處理器時間幾乎都用在喚醒程式。片段到達時程式本來就醒著，因此由它送出已累積夠久的
// 內容；計時器只負責上游停頓時的收尾，而且不隨每次送出重設，否則每次更新都要多喚醒一次。
//
// 計時器與串流由同一把鎖依序送出，close 之後不會再有事件。
type deltaBatcher struct {
	send ports.ModelEventSink

	mu      sync.Mutex
	pending domain.ModelEvent
	text    strings.Builder
	timer   *time.Timer
	armed   bool // 計時器已啟動，尚未觸發。
	sentAt  time.Time
	closed  bool
	// lastThinking 是上一個思考片段，用來辨識重送的內容。
	lastThinking string
	// err 是計時器送出時的失敗，由下一次 push 或 close 回報。
	err error
}

func batchableDelta(event domain.ModelEvent) bool {
	switch event.Type {
	case domain.ModelEventTextDelta, domain.ModelEventThinkingDelta, domain.ModelEventToolCallDelta:
		return true
	}
	return false
}

func sameDeltaTarget(a, b domain.ModelEvent) bool {
	if a.Type != b.Type || (a.ToolCall == nil) != (b.ToolCall == nil) {
		return false
	}
	return a.ToolCall == nil || *a.ToolCall == *b.ToolCall
}

// repeatsThinking 找出重送前一段，或改送完整累積值的思考片段。有些相容服務會這樣做，畫面靠
// 逐筆比對去除重複，因此這類片段必須單獨送出。
func (b *deltaBatcher) repeatsThinking(event domain.ModelEvent) bool {
	if event.Type != domain.ModelEventThinkingDelta {
		return false
	}
	previous, current := b.lastThinking, strings.TrimSpace(event.Delta)
	b.lastThinking = current
	return previous != "" && strings.HasPrefix(current, previous)
}

func (b *deltaBatcher) push(event domain.ModelEvent) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	alone := !batchableDelta(event) || event.Delta == "" || b.repeatsThinking(event)
	if b.text.Len() > 0 && (alone || !sameDeltaTarget(b.pending, event)) {
		if err := b.flush(); err != nil {
			return err
		}
	}
	if alone {
		return b.send(event)
	}
	due := time.Since(b.sentAt) >= deltaBatchInterval
	if b.text.Len() == 0 {
		if due {
			err := b.send(event)
			b.sentAt = time.Now()
			return err
		}
		b.pending = event
	}
	b.text.WriteString(event.Delta)
	if due || b.text.Len() >= deltaBatchBytes {
		return b.flush()
	}
	b.arm()
	return nil
}

func (b *deltaBatcher) arm() {
	if b.armed {
		return
	}
	b.armed = true
	if b.timer == nil {
		b.timer = time.AfterFunc(deltaBatchIdle, b.expire)
	} else {
		b.timer.Reset(deltaBatchIdle)
	}
}

func (b *deltaBatcher) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = false
	if b.closed || b.err != nil || b.text.Len() == 0 {
		return
	}
	if time.Since(b.sentAt) < deltaBatchInterval {
		b.arm() // 仍在持續輸出，由下一個片段送出。
		return
	}
	b.err = b.flush()
}

func (b *deltaBatcher) flush() error {
	if b.text.Len() == 0 {
		return nil
	}
	event := b.pending
	event.Delta = b.text.String()
	b.text.Reset()
	err := b.send(event)
	b.sentAt = time.Now()
	return err
}

// close 送完剩餘片段並停止計時器；必須在寫入回覆的結束事件之前呼叫。
func (b *deltaBatcher) close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return b.err
	}
	if b.err == nil {
		b.err = b.flush()
	}
	b.closed = true
	if b.timer != nil {
		b.timer.Stop()
	}
	return b.err
}
