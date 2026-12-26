package harness

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"sync"
	"time"
)

// 有些上游不提供視窗大小。一直用後備預算時，固定指示與工具就占去大半，每讀一份資料都要壓縮一次；
// 這裡改以上游實際接受過的輸入長度為依據逐步放寬，不依模型名稱猜測。
//
// 放寬只影響何時壓縮，以及是否改用一般視窗的流程提示。工具結果的長度與圖片仍依後備預算決定，否則預算
// 每放寬一次，已送出的內容就會改變，快取隨之失效。
//
// 超過視窗時，上游可能拒絕，也可能默默截掉開頭。後者會讓模型看不到系統指示與任務，因此回報的輸入沒有
// 隨內容增加時，那次回覆不採用，並回到已證實的長度。

const (
	// windowGrowth 是每次最多放寬到已證實長度的幾倍；一步可能同時加入多份工具結果。
	windowGrowth = 2
	// windowCapDuration 內不再嘗試更長的輸入；之後重試，使用者可能已用更大的視窗重新載入模型。
	windowCapDuration = time.Hour
	// minimumProbeGrowth 以下的增量小於估算誤差，無法判斷內容是否被截掉。
	minimumProbeGrowth = 256
)

type windowEvidence struct {
	mu     sync.Mutex
	values map[[2]string]acceptedInput
}

type acceptedInput struct {
	tokens      int
	cappedUntil time.Time
}

func (e *windowEvidence) load(session domain.Session, now time.Time) (tokens int, capped bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	value := e.values[[2]string{session.ProviderID, session.Model}]
	return value.tokens, now.Before(value.cappedUntil)
}

func (e *windowEvidence) update(session domain.Session, change func(*acceptedInput)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.values == nil {
		e.values = map[[2]string]acceptedInput{}
	}
	key := [2]string{session.ProviderID, session.Model}
	value := e.values[key]
	change(&value)
	e.values[key] = value
}

// inputProjection 是送出前對輸入長度的估計，用來判斷回報的用量是否合理。
type inputProjection struct {
	// previous 是同一段歷史上一次回報的輸入，0 代表沒有可比較的紀錄；expected 已依實測與估算的比例調整。
	previous, expected int
	// beyondFallback 代表使用後備預算的話，送出前就會先壓縮。
	beyondFallback bool
	// proven 代表剛確認過上限，而且這個長度在上限以內，不必再核對。
	proven bool
}

// projectInput 依上一次的回報推算這次的輸入；estimated 是整份請求的估算，projected 是上次回報加上新內容的估算。
func (m *ContextManager) projectInput(session domain.Session, estimated, reported, projected, fallback int) inputProjection {
	projection := inputProjection{previous: reported, expected: max(estimated, projected)}
	projection.beyondFallback = projection.expected >= int(float64(fallback)*softCompactionRatio)
	if added := projected - reported; reported > 0 && added > 0 {
		scale := float64(reported) / float64(max(1, estimated-added))
		projection.expected = reported + int(float64(added)*min(2, max(0.5, scale)))
	}
	accepted, capped := m.evidence.load(session, time.Now())
	projection.proven = capped && projection.expected <= accepted
	return projection
}

// provenBudget 依已接受過的長度放寬後備預算。
func (m *ContextManager) provenBudget(session domain.Session, fallback int, config ContextConfig) int {
	return max(fallback, min(m.assumedWindow(session), config.MaxEstimatedTokens))
}

func grownWindow(accepted int, capped bool) int {
	if capped {
		return accepted
	}
	return accepted * windowGrowth
}

// assumedWindow 是容量未知時暫時採用的視窗。
func (m *ContextManager) assumedWindow(session domain.Session) int {
	return grownWindow(m.evidence.load(session, time.Now()))
}

// recallAcceptedInput 在重新啟動後取回這段對話上次被接受的長度；沒有的話，第一個請求會改用小視窗的提示，
// 之後又換回來，整份快取要重算兩次。
func (m *ContextManager) recallAcceptedInput(ctx context.Context, session domain.Session) {
	if accepted, _ := m.evidence.load(session, time.Now()); accepted > 0 || m.declaredWindow(session) > 0 {
		return
	}
	if _, ok := m.lastOperation(ctx, session); !ok {
		return
	}
	entry, err := m.Sessions.LatestEntryOfType(ctx, session.ID, domain.SessionEntryTurnFinished)
	if err != nil {
		return
	}
	reported := 0
	switch usage := entry.Data["usage"].(type) {
	case domain.Usage:
		reported = usage.InputTokens
	case map[string]any:
		reported = int(int64Value(usage["input_tokens"]))
	}
	if reported > 0 {
		m.evidence.update(session, func(value *acceptedInput) { value.tokens = max(value.tokens, reported) })
	}
}

// observeInput 記錄上游接受的長度，並回報內容是否疑似被截掉。extended 代表請求只在上一次的內容之後附加新內容。
//
// 估算的絕對值會有誤差，但內容變長時，回報的用量一定跟著增加，因此只比較增量。只截掉一小部分時
// 可能看不出來，下一次請求的用量就會完全不變。
func (m *ContextManager) observeInput(session domain.Session, projection inputProjection, reported int, extended bool) (truncated bool) {
	if m == nil || reported <= 0 {
		return false
	}
	added := projection.expected - projection.previous
	if extended && projection.beyondFallback && !projection.proven && projection.previous > 0 && added > 0 &&
		(reported == projection.previous || (added >= minimumProbeGrowth && reported < projection.previous+added/2)) {
		m.capInput(session, projection)
		return true
	}
	m.evidence.update(session, func(value *acceptedInput) { value.tokens = max(value.tokens, reported) })
	return false
}

// rejectInput 在上游拒絕超過後備預算的請求、卻沒有說明容量時，回到已證實的長度；false 代表與長度無關。
func (m *ContextManager) rejectInput(session domain.Session, projection inputProjection, err error) bool {
	var failure interface{ RequestRejected() bool }
	if m == nil || !projection.beyondFallback || !errors.As(err, &failure) || !failure.RequestRejected() {
		return false
	}
	m.capInput(session, projection)
	return true
}

// capInput 暫停放寬。這個長度以前可以接受的話，代表模型已改用較小的視窗，先前的紀錄不再適用。
func (m *ContextManager) capInput(session domain.Session, projection inputProjection) {
	m.evidence.update(session, func(value *acceptedInput) {
		if projection.expected <= value.tokens {
			value.tokens = projection.previous
		}
		value.cappedUntil = time.Now().Add(windowCapDuration)
	})
}
