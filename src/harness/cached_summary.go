package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// 壓縮摘要若另外組一份提示，整份輸入都無法命中快取。上游的快取確實有效時，改用
// 「上一次送出的請求」，只在最後附上摘要指示：這些內容剛用過，都還在快取裡，模型也能看到
// 完整的原文，不必先把工具結果裁短。之後才取得的內容（模型的回覆與新的工具結果）還沒進快取，
// 壓縮後也會原文保留，因此不送出；上一次請求既然放得下，加上摘要指示通常也放得下。
//
// 沒有合格的摘要（改為呼叫工具、沒有標記、被截斷或請求失敗）時，退回獨立的摘要請求。

// cachedSummarySource 以先前送過的訊息與既有摘要，組出與上一次相同的請求。
type cachedSummarySource struct {
	build func(messages []domain.Message, summary string) domain.ModelRequest
	// unusable 代表模型沒有給出合格的摘要；同一個對話不再嘗試，避免每次壓縮都多付一次請求。
	unusable bool
}

// promptCacheEvidence 記住上游是否真的回報過快取命中。
type promptCacheEvidence struct {
	provider, model string
	hit, unusable   bool
	// ownPlanning 代表模型在沿用提示的規劃輪仍呼叫其他工具，之後改用專用的規劃請求。
	ownPlanning bool
	// ownFinal 代表模型在沿用提示的收斂輪仍呼叫工具，之後改用沒有工具的請求。
	ownFinal bool
}

func (e *promptCacheEvidence) observe(provider, model string, usage domain.Usage) {
	e.use(provider, model)
	e.hit = e.hit || usage.CacheReadTokens > 0
}

// confirmed 回報這個模型的上游快取是否確實有效。
func (e promptCacheEvidence) confirmed(provider, model string) bool {
	return e.hit && e.provider == provider && e.model == model
}

func (e promptCacheEvidence) summaryRejected(provider, model string) bool {
	return e.unusable && e.provider == provider && e.model == model
}

// rejectSummary 記住這個模型沒有給出合格的摘要。
func (e *promptCacheEvidence) rejectSummary(provider, model string) {
	e.use(provider, model)
	e.unusable = true
}

func (e promptCacheEvidence) planningRejected(provider, model string) bool {
	return e.ownPlanning && e.provider == provider && e.model == model
}

// rejectPlanning 記住這個模型沒有遵守附在歷史後面的規劃指示；同一個對話不再嘗試。
func (e *promptCacheEvidence) rejectPlanning(provider, model string) {
	e.use(provider, model)
	e.ownPlanning = true
}

func (e promptCacheEvidence) finalRejected(provider, model string) bool {
	return e.ownFinal && e.provider == provider && e.model == model
}

// rejectFinal 記住這個模型看得到工具就會繼續呼叫；同一個對話不再嘗試。
func (e *promptCacheEvidence) rejectFinal(provider, model string) {
	e.use(provider, model)
	e.ownFinal = true
}

// use 換了模型時清除先前的記錄。
func (e *promptCacheEvidence) use(provider, model string) {
	if e.provider != provider || e.model != model {
		*e = promptCacheEvidence{provider: provider, model: model}
	}
}

// reusesPrefix 判斷重複的開頭是否不必重算：上游回報過快取命中，或是本機推論伺服器。
func (r *Runner) reusesPrefix(evidence promptCacheEvidence, provider, model string) bool {
	return evidence.confirmed(provider, model) || r.localPrefix(provider, model)
}

// localPrefix 判斷是否為保留最近提示的本機推論伺服器。
func (r *Runner) localPrefix(provider, model string) bool {
	return r.Context != nil && r.Context.Capabilities != nil && r.Context.Capabilities.Capabilities(provider, model).ReusesPrefix
}

const (
	cachedSummaryOpen  = "<context_summary>"
	cachedSummaryClose = "</context_summary>"
	// cachedSummaryReserve 是摘要指示占用的 token 上限。
	cachedSummaryReserve = 1_000
)

type cachedSummaryKey struct{}

type cachedSummaryAttempt struct {
	source  *cachedSummarySource
	request domain.ModelRequest
}

// alreadySent 回傳上一次請求已包含的則數：最後一則模型回覆之前的內容。要被摘要取代的訊息
// 一定要包含在內，否則會遺失。
func alreadySent(messages []domain.Message, replaced int) int {
	for index := len(messages) - 1; index > replaced; index-- {
		if strings.EqualFold(messages[index].Role, "assistant") {
			return index
		}
	}
	return replaced
}

// withCachedSummary 的 retained 是 messages 結尾會原文保留的則數，unseen 是沒有列出的較新訊息。
func withCachedSummary(ctx context.Context, source *cachedSummarySource, messages []domain.Message, summary string, retained, unseen int) context.Context {
	request := source.build(messages, summary)
	request.UserPrompt = strings.TrimSpace(request.UserPrompt + "\n\n" + cachedSummaryPrompt(retained, unseen))
	request.Metadata = map[string]any{"phase": "context_compaction"}
	return context.WithValue(ctx, cachedSummaryKey{}, cachedSummaryAttempt{source: source, request: request})
}

func cachedSummaryPrompt(retained, unseen int) string {
	visible := ""
	if retained > 0 {
		visible = fmt.Sprintf("以上最後 %d 則訊息仍會原文保留，只需概述；", retained)
	}
	return fmt.Sprintf(`<harness_note>
Harness 必須先壓縮這段對話才能繼續。這一輪不要執行任務、不要回答使用者，也不要呼叫任何工具；只輸出一份精確、可延續工作的繁體中文摘要，整份放在 %s 與 %s 之間，標記以外不要有任何文字。

摘要會取代較早的對話，既有的 session_summary 也要合併進來。%s另有 %d 則更新的訊息也會原文保留，但沒有列在這裡，不要推測它們的內容，也不要把尚未看到結果的工作寫成已完成。系統指示、工具說明與 harness_note 每一輪都會重新提供，不必寫入。%s
</harness_note>`, cachedSummaryOpen, cachedSummaryClose, visible, unseen, summaryRules)
}

// summaryBudget 是摘要請求的輸入上限。摘要指示很短，視窗快滿時可以借用輸出保留；
// 已宣告的輸出上限不可借用，否則有些伺服器會直接拒絕。
func (m *ContextManager) summaryBudget(ctx context.Context, session domain.Session, budget int) int {
	window, output := m.knownWindow(ctx, session), 0
	if window <= 0 {
		window = unknownWindowBudget
	}
	if m.Capabilities != nil {
		output = m.Capabilities.Capabilities(session.ProviderID, session.Model).MaxOutputTokens
	}
	return budget + min(cachedSummaryReserve, max(0, window-output-budget))
}

// canSummarizeFromCache 確認請求放得下，而且摘要沒有指定其他模型。
func canSummarizeFromCache(ctx context.Context, session domain.Session, config ContextConfig, tokens, budget int) bool {
	routes := contextSummaryRoutes(session, config)
	if len(routes) != 1 || tokens+cachedSummaryReserve > budget {
		return false
	}
	// 原文請求比獨立摘要長；快用完 Run 的 token 額度時，不可因此提前結束工作。
	tracker, _ := ctx.Value(runBudgetContextKey{}).(*runBudgetTracker)
	return tracker == nil || tracker.budget.MaxTokens <= 0 || tracker.tokens+2*tokens < tracker.budget.MaxTokens
}

// summarizeFromCache 回傳空字串代表沒有可用的結果，由呼叫端改用獨立的摘要請求。
func (m *ContextManager) summarizeFromCache(ctx context.Context, config ContextConfig) (string, error) {
	attempt, ok := ctx.Value(cachedSummaryKey{}).(cachedSummaryAttempt)
	if !ok {
		return "", nil
	}
	response, err := streamWithBudget(ctx, m.Model, attempt.request, nil, m.counter())
	if errors.Is(err, errRunBudgetTokens) {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	summary := ""
	if err == nil && len(response.ToolCalls) == 0 {
		summary = taggedSummary(response.Content)
	}
	logger := logging.Or(m.Logger).With("input_tokens", response.Usage.InputTokens, "cache_read_tokens", response.Usage.CacheReadTokens)
	if summary == "" {
		attempt.source.unusable = true
		logger.Warn("cached context summary was unusable; using a separate request", "tool_calls", len(response.ToolCalls), "stop_reason", response.StopReason, "error", err)
		return "", nil
	}
	logger.Info("context summary reused the cached prompt prefix")
	if utf8.RuneCountInString(summary) > config.MaxSummaryCharacters {
		summary = truncateMiddle(summary, config.MaxSummaryCharacters)
	}
	return summary, nil
}

// taggedSummary 只接受開頭與結尾標記都完整的摘要；被截斷或改為回答任務時沒有結尾標記。
func taggedSummary(content string) string {
	_, rest, opened := strings.Cut(content, cachedSummaryOpen)
	end := strings.LastIndex(rest, cachedSummaryClose)
	if !opened || end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}
