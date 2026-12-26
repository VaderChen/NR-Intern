package harness

import (
	"AgenticService/src/domain"
)

// 文字工具協定把工具目錄寫在提示最前面，多一個工具就會讓整段對話重新計算。目錄只是文字，
// 不需要上游配合：對話期間沿用同一份目錄，之後才公開的工具（find_tools 取回的、Shell 失敗後的備援）
// 以註記附上完整定義。執行端接受的工具不受影響。

// splitTextCatalog 把這一輪公開的工具分成「目錄已有的」與「改以註記提供的」。目錄中有工具必須移除，
// 或新增的定義不比重新計算便宜時，重建整份目錄；recomputed 是重建時要重新計算的 token 數。
func (r *Runner) splitTextCatalog(listed []string, active []domain.ToolDefinition, recomputed int) (kept, added []domain.ToolDefinition) {
	names := make(map[string]bool, len(listed))
	for _, name := range listed {
		names[name] = true
	}
	for _, definition := range active {
		if names[definition.Name] {
			kept = append(kept, definition)
		} else {
			added = append(added, definition)
		}
	}
	if len(added) == 0 || len(kept) == 0 || len(kept) != len(names) || r.Context.counter().EstimateTools(added) > recomputed/2 {
		return active, nil
	}
	return kept, added
}

// addedToolsNote 是目錄以外的工具定義，格式與目錄相同。
func addedToolsNote(added []domain.ToolDefinition) string {
	if len(added) == 0 {
		return ""
	}
	encoded, err := instructionCatalog(added)
	if err != nil {
		return ""
	}
	return "## 新增的可用工具\n\n以下工具接在工具目錄之後，現在就能以相同的工具指令協定呼叫：" + encoded
}

func definitionNames(definitions []domain.ToolDefinition) []string {
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}
