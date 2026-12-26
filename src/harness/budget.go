package harness

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

var errRunBudgetWallClock = errors.New("run wall-clock budget exhausted")
var errRunBudgetTokens = errors.New("Run Token 預算不足或已耗盡")

type runBudgetContextKey struct{}

type runBudgetTracker struct {
	budget    domain.RunBudget
	startedAt time.Time
	turns     int
	tokens    int
	toolCalls int
	reported  domain.Usage
	byModel   map[string]domain.RunUsage
	tokenStop *domain.RunBudgetExceeded
	// reminded 記錄已提醒過快用完的上限。
	reminded map[string]bool
}

func newRunBudgetTracker(budget domain.RunBudget, startedAt time.Time) *runBudgetTracker {
	if budget.MaxTurns <= 0 {
		budget.MaxTurns = DefaultMaxTurns
	}
	return &runBudgetTracker{budget: budget, startedAt: startedAt, byModel: map[string]domain.RunUsage{}}
}

// context 讓 wall-clock 成為真正的執行上限；只在回合邊界檢查會讓長時間 shell/SSH
// 繼續佔用資源，失去 budget 作為安全煞車的意義。
func (t *runBudgetTracker) context(parent context.Context) (context.Context, context.CancelFunc) {
	if t.budget.MaxWallClock <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeoutCause(parent, t.budget.MaxWallClock, errRunBudgetWallClock)
}

func (t *runBudgetTracker) startTurn(turn int) {
	t.turns = turn
}

func (t *runBudgetTracker) turnsExceeded() *domain.RunBudgetExceeded {
	if t.budget.MaxTurns <= 0 || t.turns < t.budget.MaxTurns {
		return nil
	}
	return t.exceeded(
		domain.RunBudgetResourceTurns,
		int64(t.budget.MaxTurns),
		int64(t.turns),
	)
}

// 執行上限快到時附加的提醒。模型看不到上限就無法安排剩下的工作，只會做到一半被停下。
const (
	// closingTurns 是提醒時還剩的回合數（含當回合）；上限本來就很小時不提醒。
	closingTurns          = 5
	minTurnsForClosing    = 2 * closingTurns
	closingBudgetFraction = 0.9
)

const closingNoteTitle = "## 執行上限提醒\n\n"

// closingNote 在任一上限快用完時回傳一次提醒，同一種上限不重複。最後一個回合改請模型交代進度，
// 否則使用者只會看到固定的暫停說明。
func (t *runBudgetTracker) closingNote(now time.Time) string {
	if t.budget.MaxTurns >= minTurnsForClosing && t.lastTurn() {
		return closingNoteTitle + "這是這次執行的最後一個回合。請不要再呼叫工具，直接以文字回覆使用者：已完成則提供結果，未完成則說明已完成的部分、尚未完成的部分與接續的下一步。不可把尚未執行或驗證的工作說成已完成。"
	}
	remind := func(resource, amount string) string {
		if t.reminded == nil {
			t.reminded = map[string]bool{}
		}
		if t.reminded[resource] {
			return ""
		}
		t.reminded[resource] = true
		return closingNoteTitle + amount + "用完時 Harness 會自動暫停，使用者說「繼續」後才會接著做。來得及就照常完成；來不及時優先處理最重要的部分，讓目前步驟停在可以接續的狀態，不要開始做不完的新工作。"
	}
	used := func(value, limit float64) bool { return limit > 0 && value >= limit*closingBudgetFraction }
	left := t.budget.MaxTurns - t.turns + 1
	if t.budget.MaxTurns >= minTurnsForClosing && left <= closingTurns {
		if note := remind(domain.RunBudgetResourceTurns, fmt.Sprintf("這次執行最多 %d 個回合，從這一回合起還剩 %d 個。", t.budget.MaxTurns, left)); note != "" {
			return note
		}
	}
	if elapsed := now.Sub(t.startedAt); used(float64(elapsed), float64(t.budget.MaxWallClock)) {
		if note := remind(domain.RunBudgetResourceWallClock, "這次執行的時間上限只剩不到一成。"); note != "" {
			return note
		}
	}
	if used(float64(t.tokens), float64(t.budget.MaxTokens)) {
		if note := remind(domain.RunBudgetResourceTokens, "這次執行的 token 額度只剩不到一成。"); note != "" {
			return note
		}
	}
	if used(float64(t.toolCalls), float64(t.budget.MaxToolCalls)) {
		return remind(domain.RunBudgetResourceToolCalls, fmt.Sprintf("這次執行的工具呼叫額度剩 %d 次。", max(0, t.budget.MaxToolCalls-t.toolCalls)))
	}
	return ""
}

// lastTurn 代表這是最後一個回合，之後沒有機會再要求模型修正。
func (t *runBudgetTracker) lastTurn() bool {
	return t.budget.MaxTurns > 0 && t.turns >= t.budget.MaxTurns
}

func (t *runBudgetTracker) addUsage(usage domain.Usage) *domain.RunBudgetExceeded {
	t.addReportedUsage(usage)
	t.tokens += usageTokens(usage)
	if t.budget.MaxTokens > 0 && t.tokens >= t.budget.MaxTokens {
		return t.exceeded(domain.RunBudgetResourceTokens, int64(t.budget.MaxTokens), int64(t.tokens))
	}
	return nil
}

// addReportedUsage 保存 Provider 已回報的用量，但不觸發預算判斷；串流在
// Provider 回傳錯誤時仍可能先送出 usage，統計不能因此遺失，而既有 budget
// 行為也不能因錯誤回應而改變。
func (t *runBudgetTracker) addReportedUsage(usage domain.Usage) {
	t.reported.Add(usage)
}

func (t *runBudgetTracker) usageSnapshot() domain.Usage {
	return t.reported
}

func (t *runBudgetTracker) tokensExceeded() *domain.RunBudgetExceeded {
	if t.tokenStop != nil {
		value := *t.tokenStop
		value.Usage = t.usage()
		return &value
	}
	if t.budget.MaxTokens > 0 && t.tokens >= t.budget.MaxTokens {
		return t.exceeded(domain.RunBudgetResourceTokens, int64(t.budget.MaxTokens), int64(t.tokens))
	}
	return nil
}

func (t *runBudgetTracker) addModelUsage(usage domain.RunUsage) {
	key := usage.ProviderID + "\x00" + usage.Model
	if usage.Fast {
		key += "\x00fast"
	}
	value := t.byModel[key]
	value.ProviderID, value.Model, value.Fast = usage.ProviderID, usage.Model, usage.Fast
	value.InputTokens += usage.InputTokens
	value.OutputTokens += usage.OutputTokens
	value.TotalTokens += usage.TotalTokens
	value.CacheReadTokens += usage.CacheReadTokens
	value.CacheWriteTokens += usage.CacheWriteTokens
	value.WebSearches += usage.WebSearches
	t.byModel[key] = value
}

func (t *runBudgetTracker) modelUsage() []domain.RunUsage {
	keys := make([]string, 0, len(t.byModel))
	for key := range t.byModel {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	values := make([]domain.RunUsage, 0, len(keys))
	for _, key := range keys {
		values = append(values, t.byModel[key])
	}
	return values
}

// planToolCalls 只允許在剩餘額度內的前綴。模型同一輪要求的其餘呼叫會得到合成的
// budget 結果，避免執行額外副作用，同時維持 assistant/tool 配對協定。
func (t *runBudgetTracker) planToolCalls(requested int) (int, *domain.RunBudgetExceeded) {
	if requested <= 0 || t.budget.MaxToolCalls <= 0 {
		return requested, nil
	}
	remaining := t.budget.MaxToolCalls - t.toolCalls
	if remaining >= requested {
		return requested, nil
	}
	if remaining < 0 {
		remaining = 0
	}
	return remaining, t.exceeded(
		domain.RunBudgetResourceToolCalls,
		int64(t.budget.MaxToolCalls),
		int64(t.toolCalls+requested),
	)
}

func (t *runBudgetTracker) addToolCalls(count int) {
	if count > 0 {
		t.toolCalls += count
	}
}

func (t *runBudgetTracker) wallClockExceeded(ctx context.Context) *domain.RunBudgetExceeded {
	if t.budget.MaxWallClock <= 0 || !errors.Is(context.Cause(ctx), errRunBudgetWallClock) {
		return nil
	}
	return t.exceeded(
		domain.RunBudgetResourceWallClock,
		t.budget.MaxWallClock.Milliseconds(),
		time.Since(t.startedAt).Milliseconds(),
	)
}

func (t *runBudgetTracker) exceeded(resource string, limit, observed int64) *domain.RunBudgetExceeded {
	return &domain.RunBudgetExceeded{
		Resource: resource,
		Limit:    limit,
		Observed: observed,
		Usage:    t.usage(),
	}
}

func (t *runBudgetTracker) usage() domain.RunBudgetUsage {
	return domain.RunBudgetUsage{
		Turns:                 t.turns,
		WallClockMilliseconds: time.Since(t.startedAt).Milliseconds(),
		Tokens:                t.tokens,
		ToolCalls:             t.toolCalls,
	}
}

func usageTokens(usage domain.Usage) int {
	return usage.Total()
}
