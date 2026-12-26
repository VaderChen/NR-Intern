package harness

import (
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// 原生工具的定義排在提示最前面，多一個工具就會讓整段對話重新計算。上游能在對話中途接受新工具時，
// 對話期間沿用同一份開頭目錄，之後才公開的工具（find_tools 取回的、Shell 失敗後的備援、新的 Run 才相關的）
// 以註記附上定義，由轉接層轉成上游的格式。文字工具協定的做法見 text_catalog.go。
//
// 每則註記只帶當時新增的部分，先前提供過的一直有效，因此不會過期。提供過的工具必須移除或改變時，
// 重建整份目錄。

// addsTools 回報目前的模型能否在對話中途新增工具。小視窗依預算決定目錄大小，不適用。
func (r *Runner) addsTools(ctx context.Context, providerID, modelID string, session domain.Session) bool {
	return r.Context != nil && r.Context.Capabilities != nil &&
		r.Context.Capabilities.Capabilities(providerID, modelID).AddedTools && !r.Context.smallContext(ctx, session)
}

// modelChanged 判斷這一輪是否換了模型；快取依模型分開，先前的內容都無法重用。
func (r *Runner) modelChanged(sessionID, providerID, modelID string) bool {
	previous, found := r.prefixes.load(sessionID, time.Now())
	return found && previous.model != promptModel(providerID, modelID)
}

// offerTools 把這一輪公開的工具分成「開頭目錄」與「由註記提供的」，新增的部分記為新的註記。
// listed 是目前開頭目錄的工具名稱；沒有先前的目錄，或目錄、註記中有工具必須移除或改變時，重建整份目錄。
func (n *runNotes) offerTools(listed []string, active []domain.ToolDefinition) (opening, added []domain.ToolDefinition) {
	names := make(map[string]bool, len(listed))
	for _, name := range listed {
		names[name] = true
	}
	for _, definition := range active {
		if names[definition.Name] {
			opening = append(opening, definition)
		} else {
			added = append(added, definition)
		}
	}
	offered := map[string]*domain.ToolDefinition{}
	for _, entry := range n.entries {
		for _, definition := range entry.tools {
			offered[definition.Name] = definition
		}
	}
	var fresh []*domain.ToolDefinition
	keep := len(opening) > 0 && len(opening) == len(names)
	for index := 0; keep && index < len(added); index++ {
		previous := offered[added[index].Name]
		delete(offered, added[index].Name)
		if previous == nil {
			// 只保存上游看得到的內容；contract_id 用來略過重複的比對。
			fresh = append(fresh, &domain.ToolDefinition{Name: added[index].Name, Description: added[index].Description,
				InputSchema: added[index].InputSchema, ContractID: domain.ToolContractID(added[index])})
		} else {
			keep = n.sameOffer(previous, &added[index])
		}
	}
	if !keep || len(offered) > 0 {
		n.withdrawTools()
		opening, added, fresh = active, nil, nil
	}
	if len(fresh) > 0 {
		freshNames := make([]string, 0, len(fresh))
		for _, definition := range fresh {
			freshNames = append(freshNames, definition.Name)
		}
		n.entries = append(n.entries, harnessNote{kind: noteOfferedTools, tools: fresh, pending: true, run: n.run,
			text: "以下工具從現在起也可以直接呼叫：" + strings.Join(freshNames, "、") + "。"})
	}
	n.listed = make(map[string]bool, len(opening))
	for _, definition := range opening {
		n.listed[definition.Name] = true
	}
	return opening, added
}

// sameOffer 判斷註記中的定義是否仍與目前相同。契約識別含有來源版本，重新連線後可能不同，因此再比對實際送出的內容。
func (n *runNotes) sameOffer(offered, current *domain.ToolDefinition) bool {
	contract := domain.ToolContractID(*current)
	if contract == offered.ContractID || contract == n.verified[offered.Name] {
		return true
	}
	if offered.Description != current.Description {
		return false
	}
	left, leftErr := json.Marshal(offered.InputSchema)
	right, rightErr := json.Marshal(current.InputSchema)
	if leftErr != nil || rightErr != nil || !bytes.Equal(left, right) {
		return false
	}
	if n.verified == nil {
		n.verified = map[string]string{}
	}
	n.verified[offered.Name] = contract
	return true
}

// withdrawTools 移除註記提供的工具；它們已改列在開頭目錄，或這個模型不支援以註記提供。
func (n *runNotes) withdrawTools() {
	n.listed = nil
	if slices.ContainsFunc(n.entries, offersTools) {
		n.entries = slices.DeleteFunc(slices.Clone(n.entries), offersTools)
	}
}

func offersTools(entry harnessNote) bool { return len(entry.tools) > 0 }

// requestDefinitions 回傳這次請求中模型看得到的全部工具。
func requestDefinitions(request domain.ModelRequest) []domain.ToolDefinition {
	definitions := contextDefinitions(request.Tools, request.ToolReferences)
	definitions = definitions[:len(definitions):len(definitions)]
	for index := range request.History {
		for _, definition := range request.History[index].AddedTools() {
			definitions = append(definitions, *definition)
		}
	}
	return definitions
}
