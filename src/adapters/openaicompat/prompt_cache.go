package openaicompat

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// GPT-5.6 以後的模型只在最後一則訊息的結尾寫入快取。對話壓縮、撤回或換成新對話時，
// 固定的工具與指示即使逐位元組相同也沒有可用的快取，必須在它們的結尾明確標示一個快取點。
// 這些模型也自行決定快取路由；不同的 prompt_cache_key 會各自獨立，反而讓不同對話無法共用。
// 較早的模型不認得快取點，仍以 prompt_cache_key 送往同一份快取。
//
// 依據：https://developers.openai.com/api/docs/guides/prompt-caching
// 只對 OpenAI 官方端點生效：相容服務不一定認得這些欄位，可能因此拒收請求。

const cacheBreakpointField = "prompt_cache_breakpoint"

type cacheBreakpoint struct {
	Mode string `json:"mode"`
}

type chatContentPart struct {
	Type            string           `json:"type"`
	Text            string           `json:"text"`
	CacheBreakpoint *cacheBreakpoint `json:"prompt_cache_breakpoint,omitempty"`
}

var gptModelPattern = regexp.MustCompile(`^gpt-(\d{1,2})(?:\.(\d{1,2}))?(?:-|$)`)

// choosesCachePoints 判斷模型是否採用 GPT-5.6 以後的快取規則。
func (m *Model) choosesCachePoints(model string) bool {
	if m.useClaude || !m.officialOpenAI {
		return false
	}
	match := gptModelPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(model)))
	if match == nil {
		return false
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	return major > 5 || major == 5 && minor >= 6
}

// marksCachePoints 另外排除已明確拒收快取點的模型。
func (m *Model) marksCachePoints(model string) bool {
	_, rejected := m.rejectedCachePoints.Load(model)
	return !rejected && m.choosesCachePoints(model)
}

// promptCacheKey 讓較早的模型把同一個 Session 的請求送往同一份快取。
func (m *Model) promptCacheKey(sessionID, model string) string {
	if m.useClaude || !m.officialOpenAI || m.choosesCachePoints(model) {
		return ""
	}
	return strings.TrimSpace(sessionID)
}

// maxHistoryCachePoints 是歷史中的快取點數。每個請求最多寫入四個位置，另外兩個是固定指示與最後一則訊息的結尾。
const maxHistoryCachePoints = 2

// markCachePoints 標示開頭連續指示訊息的結尾，工具定義排在它們之前，一併涵蓋；以及歷史中的
// CacheBoundary：移出舊工具結果時，前一個位置以前的內容不必重算，這一個則留給下一次使用。
// 回傳標示的位置，寫法與上游錯誤訊息的 param 相同。
func markCachePoints(messages []chatMessage) []string {
	var marked []string
	if point := markInstructions(messages); point != "" {
		marked = append(marked, point)
	}
	var boundaries []*chatContentPart
	for index := range messages {
		text, ok := messages[index].Content.(string)
		if !messages[index].cacheBoundary || !ok || text == "" || len(messages[index].images) > 0 {
			continue
		}
		// 不再標示的位置仍維持相同寫法，歷史才不會改變。
		parts := []chatContentPart{{Type: "text", Text: text}}
		messages[index].Content = parts
		boundaries = append(boundaries, &parts[0])
		marked = append(marked, "messages["+strconv.Itoa(index)+"]")
	}
	for _, part := range boundaries[max(0, len(boundaries)-maxHistoryCachePoints):] {
		part.CacheBreakpoint = &cacheBreakpoint{Mode: "explicit"}
	}
	return marked
}

func markInstructions(messages []chatMessage) string {
	last := -1
	for last+1 < len(messages) && (messages[last+1].Role == "system" || messages[last+1].Role == "developer") {
		last++
	}
	if last < 0 {
		return ""
	}
	text, ok := messages[last].Content.(string)
	if !ok {
		return ""
	}
	messages[last].Content = []chatContentPart{{Type: "text", Text: text, CacheBreakpoint: &cacheBreakpoint{Mode: "explicit"}}}
	return "messages[" + strconv.Itoa(last) + "]"
}

// markCachePoints 與 Chat 協定相同；固定指示必須先移到 input。
func (request *codexRequest) markCachePoints() []string {
	var marked []string
	if point := request.moveInstructions(); point != "" {
		marked = append(marked, point)
	}
	points := 0
	for index := len(request.Input) - 1; index >= 0 && points < maxHistoryCachePoints; index-- {
		if item := &request.Input[index]; item.cacheBoundary && len(item.Content) > 0 {
			item.Content[len(item.Content)-1].CacheBreakpoint = &cacheBreakpoint{Mode: "explicit"}
			marked = append(marked, "input["+strconv.Itoa(index)+"]")
			points++
		}
	}
	return marked
}

// moveInstructions 把固定指示移到 input 開頭的 developer 訊息並標示快取點。
// 頂層 instructions 不能標示；GPT-6.2 起還會排在 input 之後，每次都以未快取計費。
func (request *codexRequest) moveInstructions() string {
	if strings.TrimSpace(request.Instructions) == "" {
		return ""
	}
	request.Input = append([]codexInputItem{{Type: "message", Role: "developer", Content: []codexContentPart{{
		Type: "input_text", Text: request.Instructions, CacheBreakpoint: &cacheBreakpoint{Mode: "explicit"},
	}}}}, request.Input...)
	request.Instructions = ""
	return "input[0]"
}

// rejectCachePoints 在上游拒收快取點或標示的那一則訊息時記住模型，並回傳是否應移除後重送。
func (m *Model) rejectCachePoints(err error, model string, marked []string) bool {
	var providerErr *ProviderError
	if len(marked) == 0 || !m.marksCachePoints(model) || !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusBadRequest {
		return false
	}
	atPoint := slices.ContainsFunc(marked, func(point string) bool { return strings.HasPrefix(providerErr.Param, point) })
	if !atPoint && !strings.Contains(providerErr.Message, cacheBreakpointField) {
		return false
	}
	m.rejectedCachePoints.Store(model, true)
	m.logger.Warn("provider rejected the prompt cache breakpoint; resending without it", "model", model)
	return true
}
