package harness

import (
	"AgenticService/src/ports"
	"container/heap"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"AgenticService/src/domain"
	"AgenticService/src/internal/textutil"
)

const (
	// findToolsToolName 是檢索模式下的「找工具」入口：目錄裡沒列出的工具
	// 都靠它取回名稱與參數，因此它必須永遠存在，否則檢索失準就是死路。
	findToolsToolName = "find_tools"
	// mcpRetrievalThreshold 以下的可選工具整份公開。目錄小的時候 schema 成本
	// 本來就低，過濾只會多一層失準風險。
	mcpRetrievalThreshold = 12
	// mcpRetrievalLimit 是第一層過濾後保留的可選工具數。
	mcpRetrievalLimit = 8
	// findToolsResultLimit 是 find_tools 單次回傳的工具數。
	findToolsResultLimit = 6
	// findToolsSchemaLimit 是單一工具 schema 的字元上限，超過就只保留形狀。
	findToolsSchemaLimit = 1200
	// findToolsNameHintLimit 是查無結果時提示的工具名稱數量上限。
	findToolsNameHintLimit = 40
	// commonTermRatio 是「共通詞」的判定門檻：出現在這個比例以上的工具裡，
	// 這個詞就不再具有區分力，權重歸零。
	commonTermRatio = 0.6
	// toolLabelWeight 是工具標題中的詞的權重，介於說明與名稱之間。
	toolLabelWeight = 2
)

// coreToolNames 永遠留在目錄裡，不受檢索影響。
//
// 這些是 Harness 自己的階段控制與最基本的探索能力：階段提示直接點名它們，
// 少了任何一個，模型會在「該用什麼」這件事上先卡一輪。它們數量固定且 schema
// 很小，留著的成本遠低於檢索失準的代價。
//
// wait_for 與 ssh_wait 刻意不在這裡。它們一度被列為核心，只因為階段提示提到
// 它們——那是錯的理由：這兩個工具會實際阻塞，wait_for 單次最長 30 分鐘，而且
// 是唯讀工具、不需要人工核准。永遠掛在目錄裡的結果是小模型隨手呼叫一次，整個
// Run 就安靜地停在那裡，畫面上跟當機一模一樣。要等待時由檢索帶出來就好。
var coreToolNames = map[string]bool{
	systemShellToolName: true,
	// 啟動背景命令後才加入目錄會讓整段提示快取失效；沒有背景命令時呼叫它會立即返回。
	domain.ShellJobToolName: true,
	"file_read":             true,
	"file_write":            true,
	"directory_list":        true,
	"file_search":           true,
	"plan_get":              true,
	"plan_create":           true,
	"plan_step_update":      true,
	// 截短註記直接點名這個工具；臨時才加入目錄會讓整段提示快取失效。
	domain.ToolResultReadName: true,
	// 只有使用者開啟子任務時才存在；開啟後固定留在目錄裡，提示開頭才不會隨需求改變。
	subtaskToolName: true,
}

// toolRetriever 是工具目錄的第一層過濾，內建工具與 MCP 工具都適用。
//
// 外掛型 MCP Server 動輒公開數十上百個工具，而工具定義（名稱、說明、JSON schema）
// 每一次請求都會整份送給模型：實測一個「HELLO」就送出 111,172 tokens，本地模型直接
// 卡死。真正的問題不是「哪些工具用不到」——使用者全部都要用——而是「這一輪用得到哪些」。
//
// 因此改成檢索：依這次的需求先挑出最相關的少數工具進入目錄，其餘工具仍然存在、
// 仍然可以呼叫，只是要透過 find_tools 取回。沒有任何工具被關掉。
//
// 內建工具同樣納入：擴充工具集打開後有近二十個內建工具，document_*、ssh_* 這些
// schema 都不小，而任何一次需求通常只會用到其中一兩個。核心工具（coreToolNames）
// 不參與檢索。
type toolRetriever struct {
	active    bool
	entries   []toolIndexEntry
	core      []toolIndexEntry // 常駐工具，只用來判斷提問有沒有新主題。
	idf       map[string]float64
	indexOnce sync.Once
	// known 只保留可選工具名稱，定義統一由 entries 持有。檢索沒命中仍可被呼叫：讓模型多跑一輪去
	// 「重新找一次已經知道名字的工具」，就是把省下來的 token 又賠回去。
	known map[string]struct{}

	mu sync.Mutex
	// revealed 是本 run 已進入目錄的 MCP 工具：第一層命中的、探索取回的、
	// 以及實際呼叫過的。後續每一輪都會繼續公開，模型才能連續使用同一個工具。
	revealed map[string]bool
	priority []string // 最新搜尋優先；同次搜尋保留相關度順序。
	// deferring 與 loaded 見 tool_deferral.go；loaded 是 revealed 的子集。
	deferring    bool
	loaded       map[string]bool
	schemaBudget int
	counter      ports.TokenCounter
	// changed 與 widenBudget 見 widen。
	changed     bool
	topic       string
	dropped     []string
	widenBudget int
	// adding 代表可在對話中途新增工具而不改變提示開頭，見 added_tools.go。
	adding bool
}

type toolIndexEntry struct {
	definition domain.ToolDefinition
	terms      map[string]float64
}

func newToolRetriever(definitions []domain.ToolDefinition, query string, enabled bool) *toolRetriever {
	retriever := &toolRetriever{
		known:    make(map[string]struct{}, len(definitions)),
		entries:  make([]toolIndexEntry, 0, len(definitions)),
		revealed: map[string]bool{},
		loaded:   map[string]bool{},
	}
	for _, definition := range definitions {
		if retrievalExempt(definition.Name) {
			retriever.core = append(retriever.core, toolIndexEntry{definition: definition})
			continue
		}
		retriever.known[definition.Name] = struct{}{}
		retriever.entries = append(retriever.entries, toolIndexEntry{
			definition: definition,
		})
	}
	if !enabled || len(retriever.entries) <= mcpRetrievalThreshold {
		return retriever
	}
	// 啟用的索引在公開 retriever 前完成，recognizable 可安全讀取完整 entry。
	retriever.ensureIndex()
	retriever.active = true
	for _, definition := range retriever.search(query, mcpRetrievalLimit) {
		retriever.revealed[definition.Name] = true
		retriever.priority = append(retriever.priority, definition.Name)
	}
	return retriever
}

// enabled 回報這個 run 是否真的啟動了檢索（目錄夠小就不會）。
func (t *toolRetriever) enabled() bool { return t != nil && t.active }

// stage 從本輪目錄中移除尚未公開的工具，並補上 find_tools。
func (t *toolRetriever) stage(definitions []domain.ToolDefinition) []domain.ToolDefinition {
	if !t.enabled() {
		return definitions
	}
	t.mu.Lock()
	t.widen(definitions)
	result := make([]domain.ToolDefinition, 0, min(len(definitions)+1, len(t.revealed)+len(coreToolNames)+1))
	shown := t.revealed
	if t.deferring && len(t.loaded) > 0 {
		shown = make(map[string]bool, len(t.revealed))
		for name := range t.revealed {
			shown[name] = !t.loaded[name]
		}
	}
	if t.schemaBudget > 0 {
		shown = map[string]bool{}
		remaining := t.schemaBudget
		catalog := make(map[string]domain.ToolDefinition, len(definitions))
		for _, d := range definitions {
			catalog[d.Name] = d
		}
		for _, name := range t.priority {
			d, ok := catalog[name]
			if !ok {
				continue
			}
			cost := t.counter.EstimateTools([]domain.ToolDefinition{d})
			if cost > remaining && len(shown) > 0 {
				continue
			}
			shown[name] = true
			remaining -= cost
		}
	}
	for _, definition := range definitions {
		if !retrievalExempt(definition.Name) && !shown[definition.Name] {
			continue
		}
		result = append(result, definition)
	}
	t.mu.Unlock()
	return append(result, findToolsDefinition(len(t.entries)))
}

// recognizable 是「允許被呼叫」的工具集合：本輪目錄再加上所有 MCP 工具。
// 目錄決定模型看得到什麼，這份集合決定執行端接不接受，兩者刻意不同。
func (t *toolRetriever) recognizable(active []domain.ToolDefinition) []domain.ToolDefinition {
	if !t.enabled() {
		return active
	}
	listed := make(map[string]bool, len(active))
	for _, definition := range active {
		listed[definition.Name] = true
	}
	result := make([]domain.ToolDefinition, 0, len(active)+len(t.entries))
	result = append(result, active...)
	for _, entry := range t.entries {
		if !listed[entry.definition.Name] {
			result = append(result, entry.definition)
		}
	}
	return result
}

// unlocked 在備援階段開放更多工具時呼叫。其中有已選入、先前卻不能列出的工具時，下一輪的目錄必定改變，
// 因此與換主題一樣一次補足，見 widen。
func (t *toolRetriever) unlocked(definitions []domain.ToolDefinition) {
	if !t.enabled() {
		return
	}
	staged := availableToolNames(stagedToolDefinitions(definitions, false))
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, definition := range definitions {
		if !staged[definition.Name] && (retrievalExempt(definition.Name) || t.revealed[definition.Name]) {
			t.changed = true
			return
		}
	}
}

// reveal 把工具加進目錄，讓後續回合看得到它。
func (t *toolRetriever) reveal(names ...string) {
	if !t.enabled() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	order := make([]string, 0, len(t.revealed)+len(names))
	seen := map[string]bool{}
	for _, group := range [][]string{names, t.priority} {
		for _, name := range group {
			if _, ok := t.known[name]; ok && !seen[name] {
				order = append(order, name)
				if !t.revealed[name] {
					t.changed = true
					if t.deferring {
						t.loaded[name] = true
					}
				}
				t.revealed[name], seen[name] = true, true
			}
		}
	}
	t.priority = order
}

func (t *toolRetriever) revealedCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.revealed)
}

// 關閉／小目錄不需要索引；若直接搜尋才補建，並保留並行搜尋的安全性。
func (t *toolRetriever) ensureIndex() {
	t.indexOnce.Do(func() {
		for index := range t.entries {
			t.entries[index].terms = indexToolTerms(t.entries[index].definition)
		}
		for index := range t.core {
			t.core[index].terms = indexToolTerms(t.core[index].definition)
		}
		t.idf = inverseDocumentFrequency(t.entries)
	})
}

type toolSearchMatch struct {
	entry int
	score float64
}

type toolSearchHeap struct {
	entries []toolIndexEntry
	matches []toolSearchMatch
}

func (h toolSearchHeap) better(left, right toolSearchMatch) bool {
	if left.score != right.score {
		return left.score > right.score
	}
	leftName, rightName := h.entries[left.entry].definition.Name, h.entries[right.entry].definition.Name
	if leftName != rightName {
		return leftName < rightName
	}
	return left.entry < right.entry // 保留原本穩定排序的同名次序。
}

func (h toolSearchHeap) Len() int           { return len(h.matches) }
func (h toolSearchHeap) Less(i, j int) bool { return h.better(h.matches[j], h.matches[i]) }
func (h toolSearchHeap) Swap(i, j int)      { h.matches[i], h.matches[j] = h.matches[j], h.matches[i] }
func (h *toolSearchHeap) Push(value any)    { h.matches = append(h.matches, value.(toolSearchMatch)) }
func (h *toolSearchHeap) Pop() any {
	last := len(h.matches) - 1
	value := h.matches[last]
	h.matches = h.matches[:last]
	return value
}

// search 依相關度排序回傳工具，分數為 0 的不回傳。
func (t *toolRetriever) search(query string, limit int) []domain.ToolDefinition {
	matches := t.rank(query, limit)
	if matches == nil {
		return nil
	}
	result := make([]domain.ToolDefinition, 0, len(matches))
	for _, match := range matches {
		result = append(result, t.entries[match.entry].definition)
	}
	return result
}

func (t *toolRetriever) rank(query string, limit int) []toolSearchMatch {
	return t.rankTerms(queryTerms(query), limit)
}

func (t *toolRetriever) rankTerms(terms map[string]bool, limit int) []toolSearchMatch {
	if t == nil || len(t.entries) == 0 || limit <= 0 || len(terms) == 0 {
		return nil
	}
	t.ensureIndex()
	matches := &toolSearchHeap{entries: t.entries, matches: make([]toolSearchMatch, 0, min(limit, len(t.entries)))}
	for index := range t.entries {
		entry := &t.entries[index]
		score := 0.0
		for term := range terms {
			if weight, ok := entry.terms[term]; ok {
				score += weight * t.idf[term]
			}
		}
		if score > 0 {
			match := toolSearchMatch{entry: index, score: score}
			if matches.Len() < limit {
				heap.Push(matches, match)
			} else if matches.better(match, matches.matches[0]) {
				matches.matches[0] = match
				heap.Fix(matches, 0)
			}
		}
	}
	sort.Slice(matches.matches, func(i, j int) bool {
		return matches.better(matches.matches[i], matches.matches[j])
	})
	return matches.matches
}

func queryTerms(query string) map[string]bool {
	terms := map[string]bool{}
	textutil.VisitSearchTerms(query, func(term string) {
		terms[term] = true
	})
	return terms
}

// termsBeyondCore 去掉提問中常駐工具名稱與標題已有的詞。說明不算：順帶提到不代表工具就是做這件事。
func (t *toolRetriever) termsBeyondCore(query string) map[string]bool {
	t.ensureIndex()
	terms := queryTerms(query)
	for index := range t.core {
		for term, weight := range t.core[index].terms {
			if weight >= toolLabelWeight {
				delete(terms, term)
			}
		}
	}
	return terms
}

// execute 處理 find_tools 呼叫，回傳工具名稱與呼叫參數，並把命中的工具
// 加進目錄，讓模型下一輪可以直接呼叫。
func (t *toolRetriever) execute(call domain.ToolCall) domain.ToolExecution {
	result := domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name}
	query := ""
	for _, key := range []string{"query", "keywords", "q", "text"} {
		if value, ok := call.Arguments[key]; ok {
			query = strings.TrimSpace(fmt.Sprint(value))
			if query != "" {
				break
			}
		}
	}
	if query == "" {
		result.Content = "find_tools 需要 query 參數，例如 {\"query\": \"製令 狀態\"}。"
		result.IsError = true
		return result
	}
	namesInQuery := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	})
	var matches []domain.ToolDefinition
	exact := make(map[string]bool, len(namesInQuery))
	for _, name := range namesInQuery {
		exact[name] = true
	}
	for _, entry := range t.entries {
		if exact[strings.ToLower(entry.definition.Name)] {
			matches = append(matches, entry.definition)
		}
	}
	limit := findToolsResultLimit
	if t.schemaBudget > 0 {
		limit = 1
	}
	if len(matches) == 0 {
		matches = t.search(query, limit)
	} else {
		matches = matches[:min(len(matches), limit)]
	}
	if len(matches) == 0 {
		result.Content = fmt.Sprintf("找不到符合「%s」的工具。%s", query, t.nameHint())
		result.Details = map[string]any{"query": query, "matched": 0}
		return result
	}
	names := make([]string, 0, len(matches))
	payload := make([]map[string]any, 0, len(matches))
	for _, definition := range matches {
		names = append(names, definition.Name)
		entry := map[string]any{"name": definition.Name}
		if description := strings.TrimSpace(definition.Description); description != "" {
			entry["description"] = description
		}
		if schema := compactSchema(definition.InputSchema); schema != nil {
			entry["input_schema"] = schema
		}
		payload = append(payload, entry)
	}
	t.mu.Lock()
	t.topic = query
	t.mu.Unlock()
	t.reveal(names...)
	encoded, err := json.Marshal(payload)
	if err != nil {
		result.Content = "工具目錄序列化失敗：" + err.Error()
		result.IsError = true
		return result
	}
	result.Content = "以下工具現在可以直接呼叫：\n" + string(encoded)
	result.Details = map[string]any{"query": query, "matched": len(matches), "tools": names}
	return result
}

func (t *toolRetriever) nameHint() string {
	names := make([]string, 0, len(t.entries))
	for _, entry := range t.entries {
		names = append(names, entry.definition.Name)
	}
	sort.Strings(names)
	total := len(names)
	if total == 0 {
		return "目前沒有可用的 MCP 工具。"
	}
	if total > findToolsNameHintLimit {
		names = names[:findToolsNameHintLimit]
		return fmt.Sprintf("可用工具共 %d 個，前 %d 個為：%s。請換關鍵字再找一次。", total, len(names), strings.Join(names, "、"))
	}
	return fmt.Sprintf("可用工具共 %d 個：%s。", total, strings.Join(names, "、"))
}

func findToolsDefinition(total int) domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:     findToolsToolName,
		Label:    "搜尋 MCP 工具",
		Category: "mcp",
		Description: fmt.Sprintf(
			"依關鍵字搜尋目錄未列出的工具（內建與 MCP 共 %d 個可用），回傳工具名稱與呼叫參數，取回後即可直接呼叫。目錄只列出與這次需求最相關的工具，需要其他能力或其他資料時先用這個搜尋，不要因為目錄沒有就回答做不到。",
			total,
		),
		ReadOnly: true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "關鍵字，可用中文，例如「製令 狀態」、「部門 人員」或「PDF 讀取」。",
				},
			},
			"required":             []any{"query"},
			"additionalProperties": false,
		},
	}
}

// compactSchema 在 schema 過大時只保留形狀（型別、必填、參數名與型別），
// 捨棄說明與列舉值。截斷 JSON 會產生無法解析的 schema，因此改成降級而非截斷。
func compactSchema(schema map[string]any) map[string]any {
	if len(schema) == 0 {
		return nil
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	if len(encoded) <= findToolsSchemaLimit {
		return schema
	}
	compact := map[string]any{"type": "object"}
	if required, ok := schema["required"]; ok {
		compact["required"] = required
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return compact
	}
	shapes := make(map[string]any, len(properties))
	for name, value := range properties {
		property, ok := value.(map[string]any)
		if !ok {
			shapes[name] = map[string]any{}
			continue
		}
		shape := map[string]any{}
		if kind, ok := property["type"]; ok {
			shape["type"] = kind
		}
		shapes[name] = shape
	}
	compact["properties"] = shapes
	return compact
}

func indexToolTerms(definition domain.ToolDefinition) map[string]float64 {
	terms := map[string]float64{}
	add := func(text string, weight float64) {
		textutil.VisitSearchTerms(text, func(term string) {
			if terms[term] < weight {
				terms[strings.Clone(term)] = weight
			}
		})
	}
	add(definition.Description, 1)
	add(definition.Label, toolLabelWeight)
	add(definition.Name, 3)
	return terms
}

// inverseDocumentFrequency 壓低共通詞的權重。外掛型 Server 的工具名稱高度重複
// （每一個都叫 *_query），沒有這層加權，任何含「query」的問題都會命中整份目錄。
//
// 出現在大半個目錄裡的詞直接歸零：它區分不出任何東西，卻會讓排序變成隨機取樣，
// 把真正相關的工具擠出名單。這種詞不該影響選擇，該由問題裡比較明確的詞決定。
func inverseDocumentFrequency(entries []toolIndexEntry) map[string]float64 {
	frequency := map[string]int{}
	for _, entry := range entries {
		for term := range entry.terms {
			frequency[term]++
		}
	}
	total := float64(len(entries))
	weights := make(map[string]float64, len(frequency))
	for term, count := range frequency {
		if total > 0 && float64(count)/total >= commonTermRatio {
			weights[term] = 0
			continue
		}
		weights[term] = math.Log(1 + total/float64(1+count))
	}
	return weights
}

// tokenizeForRetrieval 把文字切成可比對的詞：ASCII 取連續英數字，CJK 取連續兩字。
// 中文沒有空白分詞，bigram 是不需要詞庫就能用的最小單位——「製令狀態」會產生
// 「製令」「令狀」「狀態」，足以對上工具說明裡的同一組字。
func tokenizeForRetrieval(text string) []string {
	terms := []string{}
	textutil.VisitSearchTerms(text, func(term string) { terms = append(terms, strings.Clone(term)) })
	return terms
}

// retrievalExempt 回報這個工具是否不參與檢索（核心工具與 find_tools 本身）。
func retrievalExempt(name string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(name))
	return coreToolNames[trimmed] || trimmed == findToolsToolName
}

func isMCPToolName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "mcp__")
}
