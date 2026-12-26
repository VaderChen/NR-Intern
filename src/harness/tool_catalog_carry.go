package harness

import (
	"AgenticService/src/domain"
	"slices"
	"strings"
)

const (
	// carriedCatalogLimit 是必須更換目錄時，新舊工具合計保留的數量。
	carriedCatalogLimit = 2 * mcpRetrievalLimit
	// widenedCatalogLimit 是補足目錄後的可選工具上限。工具太多會讓模型不容易選對，因此不整份公開。
	widenedCatalogLimit = 48
	// carriedRelevanceRatio 是值得更換目錄的相關度門檻（相對於最相關的工具）。
	carriedRelevanceRatio = 0.8
)

// 工具定義排在提示最前面，多一個或少一個工具就會讓整段歷史無法重用快取。檢索又依每次
// 提問重新排名，尾端名次幾乎每次都不同，結果是每則新訊息都要重讀整段歷史。因此
// Runner.catalogs 會記住每個對話最近一次的目錄，只存工具名稱。

// carry 以同一對話上次的目錄為基礎。這次提問本身最相關的工具都已在其中時，目錄維持不變；
// 出現明顯相關的新工具才更換，這時快取本來就會失效，便一併補上檢索的其他結果。
//
// 只看 current 而不看併入前幾則訊息的檢索字串：後者的尾端名次每次都會變動，多半只是
// 沾到一個共通詞。沒被列入的工具仍可經 find_tools 取回，也仍可直接呼叫。
// known 代表這個對話先前送出過目錄（可以是空的）。t.adding 時新增工具不影響快取，移除才會：
// 只加入相關的新工具，不補上其他結果，也不移出先前的。
func (t *toolRetriever) carry(previous []string, known bool, current string) {
	if !t.enabled() {
		return
	}
	var names []string
	carried := make(map[string]bool, len(previous))
	for _, name := range previous {
		if _, ok := t.known[name]; ok && !carried[name] {
			names, carried[name] = append(names, name), true
		}
	}
	if len(names) == 0 && !known {
		return
	}
	relevant := t.relevantTools(current)
	changed := slices.ContainsFunc(relevant, func(name string) bool { return !carried[name] })
	t.mu.Lock()
	defer t.mu.Unlock()
	if changed && t.adding && len(names)+len(relevant) <= widenedCatalogLimit {
		names, changed = append(relevant, names...), false
	} else if changed {
		names = append(append(relevant, t.priority...), names...)
	}
	t.changed, t.topic, t.dropped = changed, current, nil
	t.priority = t.priority[:0:0]
	t.revealed = make(map[string]bool, carriedCatalogLimit)
	for _, name := range names {
		if t.revealed[name] {
			continue
		}
		if changed && len(t.priority) == carriedCatalogLimit {
			t.dropped = append(t.dropped, name)
			continue
		}
		t.priority = append(t.priority, name)
		t.revealed[name] = true
	}
}

// blockingToolNames 會讓 Run 停下來等待，只由檢索帶出，不因補足目錄而公開（見 coreToolNames）。
var blockingToolNames = map[string]bool{"wait_for": true, "ssh_wait": true}

// widen 在目錄已經更換時，一併補上之後可能用到的工具：這次整段歷史本來就要重新計算，
// 之後換主題就不必再算一次。補入的定義以 widenBudget 為限，通常不超過重新計算的歷史，
// 只要少更換一次就划算。沒有更換時不動目錄。
//
// 先補與這次主題相關的，再補目錄裡已有的 MCP Server，最後是內建工具。後兩者整組放得下才補：
// 只補一部分，下次換主題多半還是要更換，等於多帶了工具又重算一次。其他 Server 用不用得到
// 無從判斷，還會帶進操作說明，因此不補。先前已整組公開、因這次更換才移出的例外，能放回幾個
// 就放回幾個：否則目錄會縮回 carriedCatalogLimit，回到原本的主題又要重算。呼叫端必須持有 mu。
func (t *toolRetriever) widen(definitions []domain.ToolDefinition) {
	if !t.changed {
		return
	}
	t.changed = false
	if t.widenBudget <= 0 || t.deferring || t.schemaBudget > 0 {
		return
	}
	const builtin = ""
	groups := map[string][]domain.ToolDefinition{}
	var order []string
	for name := range t.revealed {
		if server := mcpServerPrefix(name); server != builtin && groups[server] == nil {
			groups[server] = []domain.ToolDefinition{}
			order = append(order, server)
		}
	}
	slices.Sort(order)
	hidden := map[string]bool{}
	for _, definition := range definitions {
		name, server := definition.Name, mcpServerPrefix(definition.Name)
		if _, known := t.known[name]; !known || t.revealed[name] || blockingToolNames[name] ||
			server != builtin && groups[server] == nil {
			continue
		}
		hidden[name] = true
		groups[server] = append(groups[server], definition)
	}
	remaining := t.widenBudget
	add := func(group []domain.ToolDefinition) bool {
		group = slices.DeleteFunc(slices.Clone(group), func(definition domain.ToolDefinition) bool { return !hidden[definition.Name] })
		cost := t.counter.EstimateTools(group)
		if len(group) == 0 {
			return true
		}
		if cost > remaining || len(t.revealed)+len(group) > widenedCatalogLimit {
			return false
		}
		remaining -= cost
		for _, definition := range group {
			t.priority = append(t.priority, definition.Name)
			t.revealed[definition.Name] = true
			delete(hidden, definition.Name)
		}
		return true
	}
	for _, match := range t.rank(genericRequestWords.Replace(t.topic), widenedCatalogLimit) {
		add([]domain.ToolDefinition{t.entries[match.entry].definition})
	}
	dropped := t.dropped
	t.dropped = nil
	for _, server := range append(order, builtin) {
		covered := !slices.ContainsFunc(groups[server], func(definition domain.ToolDefinition) bool {
			return hidden[definition.Name] && !slices.Contains(dropped, definition.Name)
		})
		if covered {
			for _, definition := range groups[server] {
				add([]domain.ToolDefinition{definition})
			}
			continue
		}
		if !add(groups[server]) {
			return
		}
	}
}

// mcpServerPrefix 取出 mcp__<server>__ 中的 Server；內建工具回傳空字串。
func mcpServerPrefix(name string) string {
	if parts := strings.SplitN(name, "__", 3); len(parts) == 3 && isMCPToolName(name) {
		return parts[1]
	}
	return ""
}

// widenBudget 是這一輪更換目錄時可以多帶的工具定義量（token）。開頭無法重用時為 0：
// 那時多帶的定義每一輪都要重新計算，沒有好處。
func (r *Runner) widenBudget(session domain.Session, cached bool, inputTokens int) int {
	if !cached || r.Context == nil {
		return 0
	}
	budget, _ := r.Context.BudgetDiagnostics(session)
	return min(inputTokens, budget/16)
}

// genericRequestWords 是幾乎每種工具都會用到的動作與泛稱，以及沒有主題意義的詞。只對上這些詞
// 不代表換了主題：「建立計畫並整理重點」不該因為「建立」就換進文件工具，「繼續」也不該因為
// 「中止 LOOP」的說明提到繼續就換進它，讓整段歷史重新計算。
var genericRequestWords = strings.NewReplacer(
	"建立", " ", "新增", " ", "查詢", " ", "查看", " ", "讀取", " ", "更新", " ", "修改", " ", "刪除", " ",
	"整理", " ", "檢查", " ", "搜尋", " ", "取得", " ", "列出", " ", "顯示", " ", "執行", " ", "處理", " ",
	"使用", " ", "分析", " ", "確認", " ", "說明", " ", "資料", " ", "內容", " ", "工具", " ",
	"繼續", " ", "再試", " ", "重試", " ", "一次", " ", "一下", " ", "一份", " ", "沒有", " ", "什麼", " ",
	"如何", " ", "目前", " ", "現在", " ", "剛才", " ", "可以", " ", "需要", " ", "這個", " ", "這些", " ",
	"進度", " ", "個", " ",
)

// relevantTools 回傳與提問相關度接近最高分的工具。通用詞與常駐工具名稱、標題已有的詞都不計分：
// 「第二個檔案寫了什麼」用 file_read 就能完成，不必為了檔案比對工具更換目錄。
func (t *toolRetriever) relevantTools(current string) []string {
	var names []string
	matches := t.rankTerms(t.termsBeyondCore(genericRequestWords.Replace(current)), mcpRetrievalLimit)
	for _, match := range matches {
		if match.score < matches[0].score*carriedRelevanceRatio {
			break
		}
		names = append(names, t.entries[match.entry].definition.Name)
	}
	return names
}

// catalog 回傳目前公開的可選工具，最新搜尋取得的排在前面。
func (t *toolRetriever) catalog() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.priority...)
}
