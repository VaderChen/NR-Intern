package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// 網路搜尋由使用者在 Provider 設定開啟：Anthropic 執行搜尋並把結果交給模型，每一次搜尋另外計費。
// 採用不執行程式碼的基本版本，所有模型都支援，也不影響零資料保留。
//
// 依據：https://platform.claude.com/docs/en/agents-and-tools/tool-use/web-search-tool

const (
	claudeSearchName = "web_search"
	// claudeSearchLimit 是一個回合最多的搜尋次數，避免單一問題產生大量費用。
	claudeSearchLimit = 5
	// claudePauseLimit 是同一則回覆最多接續幾次；超過時採用已收到的內容。
	claudePauseLimit = 5
)

// searchesWeb 判斷這次請求是否提供網路搜尋。壓縮摘要等一次性的請求不需要，已有同名工具時也不提供。
func (m *Model) searchesWeb(request domain.ModelRequest) bool {
	return m.webSearch && !m.searchRejected.Load() && request.SessionID != "" && request.Metadata["phase"] == nil && len(request.Tools) > 0 &&
		!slices.ContainsFunc(request.Tools, func(tool domain.ToolDefinition) bool { return tool.Name == claudeSearchName })
}

func claudeSearchDefinition() map[string]any {
	return map[string]any{"type": "web_search_20250305", "name": claudeSearchName, "max_uses": claudeSearchLimit}
}

// rejectSearch 在組織停用搜尋時改送沒有搜尋的請求，並回傳要顯示的說明。
func (m *Model) rejectSearch(err *ProviderError, body *requestBody) string {
	message := strings.ToLower(err.Message)
	if !body.searches || err.StatusCode != http.StatusBadRequest || !strings.Contains(message, "web search") && !strings.Contains(message, claudeSearchName) {
		return ""
	}
	m.searchRejected.Store(true)
	return "上游不接受網路搜尋，這次改為不使用搜尋。請到 Claude Console 確認組織是否允許。"
}

// claudeReply 是一則回覆在各區塊之間累積的狀態。上游可能中途暫停，接續的部分屬於同一則回覆。
type claudeReply struct {
	id                 string
	content, reasoning string
	// blocks 是依原順序收到的區塊，接續時必須原樣送回。
	blocks  []claudeBlock
	sources claudeSources
	usage   domain.Usage
	// prompt 是第一次請求的輸入量。伺服器執行搜尋時，回報的用量是多次推論的合計。
	prompt int
	// last 代表不再接續：又暫停時採用已收到的內容。
	last bool
	// dropped 代表移除了沒有結果的搜尋，與上游保存的回覆不同。
	dropped bool
}

const claudePaused = "pause_turn"

// parseClaudeBlock 解讀一個內容區塊。搜尋結果含有加密內容，必須原樣送回，因此保留原始 JSON。
func parseClaudeBlock(data []byte) (block claudeBlock, err error) {
	if err = json.Unmarshal(data, &block); err == nil && block.Type == "web_search_tool_result" {
		var raw struct {
			Content json.RawMessage `json:"content"`
		}
		if err = json.Unmarshal(data, &raw); err == nil {
			block.Content = raw.Content
		}
	}
	return block, err
}

// claudeSearchQuery 回傳要顯示的搜尋內容。
func claudeSearchQuery(block claudeBlock) string {
	var input struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(block.Input, &input)
	return strings.Join(strings.Fields(input.Query), " ")
}

// claudeSearchFailure 回傳搜尋失敗的代碼；成功時為空字串。
func claudeSearchFailure(block claudeBlock) string {
	var failure struct {
		Code string `json:"error_code"`
	}
	raw, _ := block.Content.(json.RawMessage)
	_ = json.Unmarshal(raw, &failure) // 成功時是陣列。
	return failure.Code
}

// withoutPendingSearches 移除沒有結果的搜尋。模型同時呼叫工具時，上游要等下一則只含工具結果的訊息才執行搜尋，
// 而 Harness 會在結果後面加上註記；移除後模型仍可再搜尋一次。
func withoutPendingSearches(blocks []claudeBlock) []claudeBlock {
	return slices.DeleteFunc(slices.Clone(blocks), func(block claudeBlock) bool {
		return block.Type == "server_tool_use" && !slices.ContainsFunc(blocks, func(result claudeBlock) bool { return result.ToolUseID == block.ID })
	})
}

// claudeSources 收集回覆引用的來源。顯示搜尋得到的內容時，必須附上可以開啟的來源。
type claudeSources []claudeSource

type claudeSource struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

// cite 回傳接在引用文字後面的編號，例如「 [1][3]」。
func (s *claudeSources) cite(citations json.RawMessage) string {
	var cited []claudeSource
	if json.Unmarshal(citations, &cited) != nil {
		return ""
	}
	var marks []string
	for _, source := range cited {
		address, err := url.Parse(source.URL)
		if err != nil || address.Host == "" || address.Scheme != "https" && address.Scheme != "http" {
			continue
		}
		index := slices.IndexFunc(*s, func(known claudeSource) bool { return known.URL == source.URL })
		if index < 0 {
			index = len(*s)
			*s = append(*s, source)
		}
		if mark := fmt.Sprintf("[%d]", index+1); !slices.Contains(marks, mark) {
			marks = append(marks, mark)
		}
	}
	if len(marks) == 0 {
		return ""
	}
	return " " + strings.Join(marks, "")
}

// 標題來自外部網頁，不可影響清單的格式。
var claudeTitleEscaper = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `<`, `\<`, "`", "\\`", `*`, `\*`, `_`, `\_`, `!`, `\!`)

// list 是附在回覆最後的來源清單。
func (s claudeSources) list() string {
	if len(s) == 0 {
		return ""
	}
	var output strings.Builder
	output.WriteString("\n\n來源：\n")
	for index, source := range s {
		title := strings.Join(strings.Fields(source.Title), " ")
		if title == "" {
			title = source.URL
		}
		address := strings.NewReplacer("(", "%28", ")", "%29", "<", "%3C", ">", "%3E", " ", "%20", "\n", "").Replace(source.URL)
		fmt.Fprintf(&output, "\n%d. [%s](%s)", index+1, claudeTitleEscaper.Replace(title), address)
	}
	return output.String()
}
