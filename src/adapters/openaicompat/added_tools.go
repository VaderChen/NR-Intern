package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
)

// 工具定義排在提示最前面，中途改變工具清單會讓整段對話重新計算。官方端點可以在對話中途接受新的定義：
// Claude 使用 system 訊息中的 tool_addition，OpenAI Responses 使用 additional_tools 項目。
// 相容服務可能忽略這些內容，模型就看不到工具，因此只對官方端點生效；拒收時改回直接列在工具清單。
//
// 依據：https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages
// 與 https://developers.openai.com/api/docs/guides/tools-tool-search

const claudeInlineToolsBeta = "inline-tools-2026-09-15"

// addsTools 判斷能否在對話中途提供新的工具；明確拒收過的模型除外。
func (m *Model) addsTools(model string) bool {
	_, rejected := m.rejectedAddedTools.Load(model)
	return !rejected && (m.useClaude && m.officialClaude || m.useResponses && m.officialOpenAI)
}

// listedTools 回傳工具清單加上註記提供的工具，用在不接受中途新增的模型。
func listedTools(request domain.ModelRequest) []domain.ToolDefinition {
	tools := request.Tools[:len(request.Tools):len(request.Tools)]
	for index := range request.History {
		for _, definition := range request.History[index].AddedTools() {
			tools = append(tools, *definition)
		}
	}
	return tools
}

func claudeToolDefinition(tool *domain.ToolDefinition) map[string]any {
	schema := tool.InputSchema
	if schema == nil {
		schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return map[string]any{"name": tool.Name, "description": tool.Description, "input_schema": schema}
}

// claudeAddedTool 只保存定義的位置；同一個對話沿用同一份定義，比較時不必逐欄核對。
type claudeAddedTool struct{ definition *domain.ToolDefinition }

func (t claudeAddedTool) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Type       string         `json:"type"`
		Definition map[string]any `json:"definition"`
	}{"tool_definition", claudeToolDefinition(t.definition)})
}

// claudeToolAddition 必須緊接在使用者訊息之後，而且後面只能是 assistant 訊息或結尾。
func claudeToolAddition(tools []*domain.ToolDefinition) claudeMessage {
	message := claudeMessage{Role: "system", Content: make([]claudeBlock, 0, len(tools))}
	for _, tool := range tools {
		message.Content = append(message.Content, claudeBlock{Type: "tool_addition", Tool: &claudeAddedTool{tool}})
	}
	return message
}

// rejectClaudeUpdate 在上游拒收對話中途的更新時記住模型，並回傳是否應改用原本的方式重送。
// 較舊的模型只會說不接受 system 角色，無法分辨是哪一種；先停用思考程度，仍被拒收時再停用工具。
func (m *Model) rejectClaudeUpdate(err *ProviderError, model string, body *requestBody) bool {
	if body == nil || err.StatusCode != http.StatusBadRequest {
		return false
	}
	message := strings.ToLower(err.Message)
	mentions := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(message, word) {
				return true
			}
		}
		return false
	}
	effort, tools := strings.Contains(body.beta, claudeEffortBeta), strings.Contains(body.beta, claudeInlineToolsBeta)
	switch {
	case tools && mentions("tool_addition", "tool_definition", claudeInlineToolsBeta):
		effort = false
	case effort && mentions("effort", "output_config", "anthropic-beta", "role"):
		tools = false
	case tools && mentions("anthropic-beta", "role"):
		effort = false
	default:
		return false
	}
	if effort {
		m.rejectedThinkingChanges.Store(model, true)
		m.logger.Warn("provider rejected the mid-conversation effort change; resending with the request-level setting", "model", model)
	}
	if tools {
		m.rejectedAddedTools.Store(model, true)
		m.logger.Warn("provider rejected tools added mid-conversation; listing them directly", "model", model)
	}
	return true
}

const (
	codexAdditionalTools = "additional_tools"
	codexConfigUpdate    = "configuration_update"
)

type codexAddedTool struct{ definition *domain.ToolDefinition }

func (t codexAddedTool) MarshalJSON() ([]byte, error) {
	return json.Marshal(codexTools([]domain.ToolDefinition{*t.definition})[0])
}

type codexEffort struct {
	Effort string `json:"effort"`
}

func codexToolAddition(tools []*domain.ToolDefinition) codexInputItem {
	item := codexInputItem{Type: codexAdditionalTools, Role: "developer", Tools: make([]codexAddedTool, 0, len(tools))}
	for _, tool := range tools {
		item.Tools = append(item.Tools, codexAddedTool{tool})
	}
	return item
}

// prepareCodexUpdates 決定這次請求能否把思考程度與新工具留在對話中途；不能時從註記移除，改用請求層級的設定。
// request.History 必須是可以更換訊息的複本。
func (m *Model) prepareCodexUpdates(request *domain.ModelRequest, model string) {
	addsTools, changesThinking := m.addsTools(model), m.changesThinking(model) && codexReasoningFor(request.BaseThinkingMode) != nil
	if !addsTools {
		request.Tools = listedTools(*request)
	}
	for index := range request.History {
		message := &request.History[index]
		_, marked := message.Metadata[domain.MessageThinkingMode]
		if marked && changesThinking {
			request.ThinkingMode = request.BaseThinkingMode
		}
		if (!marked || changesThinking) && (addsTools || len(message.AddedTools()) == 0) {
			continue
		}
		message.Metadata = maps.Clone(message.Metadata)
		if !addsTools {
			delete(message.Metadata, domain.MessageAddedTools)
		}
		if !changesThinking {
			delete(message.Metadata, domain.MessageThinkingMode)
		}
	}
}

// rejectCodexUpdate 的用途同 rejectClaudeUpdate；上游會指出項目的類型或位置。
func (m *Model) rejectCodexUpdate(err error, model string, input []codexInputItem) bool {
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusBadRequest {
		return false
	}
	rejected := false
	for index := range input {
		kind := input[index].Type
		if kind != codexAdditionalTools && kind != codexConfigUpdate {
			continue
		}
		point := "input[" + strconv.Itoa(index) + "]"
		if providerErr.Param != point && !strings.HasPrefix(providerErr.Param, point+".") && !strings.Contains(providerErr.Message, "'"+kind+"'") {
			continue
		}
		if kind == codexConfigUpdate {
			m.rejectedThinkingChanges.Store(model, true)
		} else {
			m.rejectedAddedTools.Store(model, true)
		}
		m.logger.Warn("provider rejected a mid-conversation update; resending without it", "model", model, "type", kind)
		rejected = true
	}
	return rejected
}
