package harness

import (
	"AgenticService/src/domain"
	"context"
	"slices"
	"strings"
)

// 延後載入讓「之後才需要的工具」不改變提示開頭。
//
// 一般情況下，find_tools 取回的工具必須加進工具清單才能呼叫，而工具清單排在提示最前面：
// 每多一個工具，整段對話就要重新計算一次。支援延後載入的 Provider 可以事先宣告全部工具，
// 只把目錄內的放進開頭，其餘等搜尋結果引用時才在那個位置展開。
//
// 因此可選工具分成兩種：目錄（revealed 扣除 loaded）固定不變；loaded 是經由引用載入的，
// 只在引用它的搜尋結果還留在歷史時有效。結果被壓縮掉之後，工具改列入目錄——那時開頭
// 本來就已經改變。

// toolCatalogState 是下一個 Run 要沿用的可選工具；loaded 只在延後載入時使用。
// fallback 代表這個對話曾因 Shell 執行失敗而公開完整的內建工具。
type toolCatalogState struct {
	names    []string
	loaded   []string
	fallback bool
}

// setDeferring 決定這一輪是否延後載入。只在沒有工具執行時呼叫。
func (t *toolRetriever) setDeferring(value bool) {
	if !t.enabled() {
		return
	}
	t.mu.Lock()
	t.deferring = value
	t.mu.Unlock()
}

// resume 沿用上次的目錄而不更換，並回傳與這次提問明顯相關、但模型還看不到的工具。
// 上次的目錄可以是空的：第一則提問沒有對上任何工具時，後面才需要的工具同樣以註記提示。
func (t *toolRetriever) resume(previous toolCatalogState, current string) []string {
	if !t.enabled() {
		return nil
	}
	relevant := t.relevantTools(current)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.priority, t.revealed, t.loaded = nil, map[string]bool{}, map[string]bool{}
	for index, group := range [][]string{previous.names, previous.loaded} {
		for _, name := range group {
			if _, ok := t.known[name]; !ok || t.revealed[name] {
				continue
			}
			t.priority = append(t.priority, name)
			t.revealed[name] = true
			if index == 1 {
				t.loaded[name] = true
			}
		}
	}
	return slices.DeleteFunc(relevant, func(name string) bool { return t.revealed[name] })
}

func (t *toolRetriever) state() toolCatalogState {
	t.mu.Lock()
	defer t.mu.Unlock()
	var value toolCatalogState
	for _, name := range t.priority {
		if t.loaded[name] {
			value.loaded = append(value.loaded, name)
		} else {
			value.names = append(value.names, name)
		}
	}
	return value
}

// deferredDefinitions 回傳不在 active 內的工具，標記為只宣告。
func deferredDefinitions(definitions, active []domain.ToolDefinition) []domain.ToolDefinition {
	listed := make(map[string]bool, len(active))
	for _, definition := range active {
		listed[definition.Name] = true
	}
	result := make([]domain.ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		if !listed[definition.Name] {
			definition.Deferred = true
			result = append(result, definition)
		}
	}
	return result
}

// loadedDefinitions 回傳目前經由引用載入的工具。
func (t *toolRetriever) loadedDefinitions(definitions []domain.ToolDefinition) []domain.ToolDefinition {
	t.mu.Lock()
	defer t.mu.Unlock()
	var result []domain.ToolDefinition
	for _, definition := range definitions {
		if t.loaded[definition.Name] {
			result = append(result, definition)
		}
	}
	return result
}

// settleLoaded 核對即將送出的歷史。引用已不在歷史裡的工具，模型看不到定義，改列入目錄。
func (t *toolRetriever) settleLoaded(references map[string][]string) (moved bool) {
	visible := map[string]bool{}
	for _, names := range references {
		for _, name := range names {
			visible[name] = true
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for name := range t.loaded {
		if !visible[name] {
			delete(t.loaded, name)
			moved = true
		}
	}
	return moved
}

// toolReferences 從歷史中的搜尋結果取出工具名稱，以工具呼叫 ID 對應。
func toolReferences(history []domain.Message) map[string][]string {
	result := map[string][]string{}
	for _, message := range history {
		if message.ToolName != findToolsToolName || message.IsError || !strings.EqualFold(message.Role, "tool") {
			continue
		}
		var names []string
		switch values := message.Metadata["tools"].(type) {
		case []string:
			names = values
		case []any:
			// 從紀錄重新載入後，字串陣列會變成 []any。
			for _, value := range values {
				if name, ok := value.(string); ok {
					names = append(names, name)
				}
			}
		}
		if len(names) > 0 {
			result[message.ToolCallID] = names
		}
	}
	return result
}

func toolHintNote(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "與這次要求最相關、但尚未載入的工具：" + strings.Join(names, "、") +
		"。需要時先以工具名稱呼叫 " + findToolsToolName + " 載入，再直接呼叫。"
}

// loadedToolGuidance 補上固定指示沒有涵蓋的使用說明。固定指示只依目錄產生，
// 之後才載入的工具若屬於新的類別或 MCP Server，說明以註記附加。
func loadedToolGuidance(shellMissing bool, catalog, loaded []domain.ToolDefinition) string {
	if len(loaded) == 0 {
		return ""
	}
	known := append(explorationSections(shellMissing, catalog), mcpGuidanceSections(catalog)...)
	servers := map[string]bool{}
	for _, definition := range catalog {
		servers[strings.TrimSpace(definition.ServerInstructions)] = true
	}
	// 目錄已附上說明的 Server 不再重複。
	fresh := slices.DeleteFunc(slices.Clone(loaded), func(definition domain.ToolDefinition) bool {
		return servers[strings.TrimSpace(definition.ServerInstructions)] && definition.ServerInstructions != ""
	})
	sections := append(explorationSections(shellMissing, append(slices.Clone(catalog), loaded...)), mcpGuidanceSections(fresh)...)
	return joinPromptSections(slices.DeleteFunc(sections, func(section string) bool { return slices.Contains(known, section) })...)
}

// contextDefinitions 回傳真正進入模型 Context 的工具：目錄內的，以及已被引用的。
func contextDefinitions(definitions []domain.ToolDefinition, references map[string][]string) []domain.ToolDefinition {
	if !slices.ContainsFunc(definitions, func(definition domain.ToolDefinition) bool { return definition.Deferred }) {
		return definitions
	}
	referenced := map[string]bool{}
	for _, names := range references {
		for _, name := range names {
			referenced[name] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(definitions), func(definition domain.ToolDefinition) bool {
		return definition.Deferred && !referenced[definition.Name]
	})
}

// changesThinking 回報目前的模型能否以註記在對話中途改變思考程度。
func (r *Runner) changesThinking(providerID, modelID string) bool {
	return r.Context != nil && r.Context.Capabilities != nil && r.Context.Capabilities.Capabilities(providerID, modelID).ThinkingChanges
}

// defersTools 回報目前的模型是否採用延後載入。小視窗依預算決定目錄大小，不適用。
func (r *Runner) defersTools(ctx context.Context, providerID, modelID string, session domain.Session) bool {
	return r.Context != nil && r.Context.Capabilities != nil &&
		r.Context.Capabilities.Capabilities(providerID, modelID).DeferredTools && !r.Context.smallContext(ctx, session)
}
