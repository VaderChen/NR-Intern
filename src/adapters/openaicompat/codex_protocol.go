package openaicompat

import (
	"AgenticService/src/domain"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const codexAuthClaim = "https://api.openai.com/auth"

type codexRequest struct {
	Model             string           `json:"model"`
	Instructions      string           `json:"instructions,omitempty"`
	Input             []codexInputItem `json:"input"`
	Tools             []codexTool      `json:"tools,omitempty"`
	ToolChoice        string           `json:"tool_choice,omitempty"`
	ParallelToolCalls bool             `json:"parallel_tool_calls"`
	Reasoning         *codexReasoning  `json:"reasoning,omitempty"`
	Include           []string         `json:"include,omitempty"`
	PromptCacheKey    string           `json:"prompt_cache_key,omitempty"`
	ServiceTier       string           `json:"service_tier,omitempty"`
	Stream            bool             `json:"stream"`
	Store             bool             `json:"store"`
}

type codexInputItem struct {
	Raw json.RawMessage `json:"-"`
	// cacheBoundary 見 domain.Message.CacheBoundary。
	cacheBoundary bool
	Type          string             `json:"type"`
	Role          string             `json:"role,omitempty"`
	Content       []codexContentPart `json:"content,omitempty"`
	CallID        string             `json:"call_id,omitempty"`
	Name          string             `json:"name,omitempty"`
	Arguments     string             `json:"arguments,omitempty"`
	// Output 用指標而不是 string：function_call_output 的 output 是**必填**，
	// 而 string 搭配 omitempty 會在空字串時讓整個欄位消失。指標讓「空字串」
	// 與「沒有這個欄位」分得開。
	//
	// 這個 omitempty 陷阱是實際發生過的事故，只是發生在中間的相容代理上：
	// 代理用 string + omitempty 重組 input，一則空的工具結果就讓 output 消失，
	// 上游回 400 Missing required parameter: 'input[N].output'。同樣的寫法在
	// 這裡也成立，所以一併防掉。
	Output *string `json:"output,omitempty"`
	// Tools 與 Reasoning 只用在對話中途的更新，見 added_tools.go。
	Tools     []codexAddedTool `json:"tools,omitempty"`
	Reasoning *codexEffort     `json:"reasoning,omitempty"`
}

type codexContentPart struct {
	Type    string `json:"type"`
	Text    string `json:"text,omitempty"`
	Refusal string `json:"refusal,omitempty"`
	// ImageURL 只用在圖片。
	ImageURL string `json:"image_url,omitempty"`
	// Filename 與 FileData 只用在 PDF。
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"`
	// CacheBreakpoint 見 prompt_cache.go。
	CacheBreakpoint *cacheBreakpoint `json:"prompt_cache_breakpoint,omitempty"`
}

// codexPlainInputItem 沒有自訂編碼方法，可由外層請求直接寫入，不必每項先編碼一份再重新檢查。
type codexPlainInputItem codexInputItem

func (item codexInputItem) MarshalJSON() ([]byte, error) {
	if len(item.Raw) > 0 {
		return item.Raw, nil
	}
	return json.Marshal(codexPlainInputItem(item))
}

// encode 產生請求本文；只有原樣重送的推理狀態使用 Raw。
func (request codexRequest) encode(previous encodedItems[codexInputItem]) (*requestBody, encodedItems[codexInputItem], error) {
	items, err := previous.encode(request.Input, func(item *codexInputItem) ([]byte, error) {
		if len(item.Raw) > 0 {
			return json.Marshal(item.Raw)
		}
		return json.Marshal((*codexPlainInputItem)(item))
	}, sameCodexItem)
	if err != nil {
		return nil, items, err
	}
	request.Input = nil
	if items.envelope, err = previous.envelope.encode(struct {
		codexRequest
		Input []any `json:"input"`
	}{request, []any{}}); err != nil {
		return nil, items, err
	}
	envelope := items.envelope.data
	// input 排在工具定義之後，最後一個空陣列才是它。
	placeholder := itemPlaceholder("input")
	body, err := spliceItems(envelope, bytes.LastIndex(envelope, placeholder), placeholder, len(items.encoded), func(index int) [][]byte {
		return items.encoded[index : index+1]
	})
	if err == nil {
		body.fast = request.ServiceTier != ""
	}
	return body, items, err
}

type codexTool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type codexReasoning struct {
	Effort  string `json:"effort"`
	Summary string `json:"summary"`
}

func buildCodexRequest(request domain.ModelRequest, modelName string, calls *callEncoder) (codexRequest, error) {
	toolChoice := strings.ToLower(strings.TrimSpace(request.ToolChoice))
	if toolChoice != "" && toolChoice != "auto" && toolChoice != "required" && toolChoice != "none" {
		return codexRequest{}, fmt.Errorf("invalid tool choice %q: expected auto, required, or none", request.ToolChoice)
	}
	tools := codexTools(request.Tools)
	if len(tools) == 0 {
		toolChoice = ""
	} else if toolChoice == "" {
		toolChoice = "auto"
	}
	return codexRequest{
		Model:             strings.ToLower(strings.TrimSpace(modelName)),
		Instructions:      codexInstructions(request),
		Input:             codexInput(request, calls),
		Tools:             tools,
		ToolChoice:        toolChoice,
		ParallelToolCalls: true,
		Reasoning:         codexReasoningFor(request.ThinkingMode),
		Include:           []string{"reasoning.encrypted_content"},
		PromptCacheKey:    strings.TrimSpace(request.SessionID),
		Stream:            true,
		Store:             false,
	}, nil
}

func codexInstructions(request domain.ModelRequest) string {
	parts := make([]string, 0, 4)
	for _, value := range []string{request.SystemPrompt, request.HostPrompt, request.ToolPrompt, request.PhasePrompt} {
		if value = strings.TrimSpace(value); value != "" {
			parts = append(parts, value)
		}
	}
	if len(parts) == 0 {
		return "You are a coding agent. Follow the user's instructions and complete the task."
	}
	return strings.Join(parts, "\n\n")
}

// emptyToolResult 代替空的工具結果送給上游。
//
// 送空字串本身是否會被上游接受並未實測，也不打算賭：中途任何一層用
// omitempty 重組請求，空字串就會變成「欄位不存在」，而 output 是必填。
// 沒有輸出的指令、讀到空檔案、沒有命中的搜尋都會產生空結果，這不是罕見情況。
// 換成一句明確的文字同時也讓模型看得出「這個工具沒有輸出」，而不是收到
// 一段空白自己揣測。
const emptyToolResult = "[工具執行完成，但沒有任何輸出。]"

// DescribeCodexInput 回傳 input 陣列的結構摘要，供 4xx 時診斷用。
//
// 只列型別與 call_id，**不含任何內容**：診斷需要的是「第 N 項是什麼」，
// 而上游只會回報索引（例如 input[40].output），光看索引無從得知那是什麼。
// 兩次靠推論修正這個錯誤都失敗過，所以留下可直接對照的紀錄。
func DescribeCodexInput(items []codexInputItem) string { return describeCodexInput(items, 0) }

func describeCodexInput(items []codexInputItem, start int) string {
	var builder strings.Builder
	for index := start; index < len(items); index++ {
		item := &items[index]
		if index > start {
			builder.WriteString(" ")
		}
		builder.WriteString(strconv.Itoa(index))
		builder.WriteString(":")
		switch item.Type {
		case "function_call":
			builder.WriteString("call/" + shortCallID(item.CallID))
		case "function_call_output":
			state := "set"
			if item.Output == nil {
				state = "nil"
			} else if *item.Output == "" {
				state = "empty"
			}
			builder.WriteString("out/" + shortCallID(item.CallID) + "/" + state)
		default:
			images := 0
			for _, part := range item.Content {
				if part.ImageURL != "" || part.FileData != "" {
					images++
				}
			}
			builder.WriteString(item.Type + "/" + item.Role + imageShape(images))
		}
	}
	return builder.String()
}

func shortCallID(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 10 {
		return value[:10]
	}
	if value == "" {
		return "<空>"
	}
	return value
}

func codexInput(request domain.ModelRequest, calls *callEncoder) []codexInputItem {
	items := make([]codexInputItem, 0, len(request.History)*2+2)
	appendMessage := func(role, text string, images ...domain.ImageRef) {
		text = strings.TrimSpace(text)
		if text == "" && len(images) == 0 {
			return
		}
		textType := "input_text"
		if role == "assistant" {
			textType = "output_text"
		}
		content := make([]codexContentPart, 0, len(images)+1)
		for _, image := range images {
			content = append(content, codexContent(image))
		}
		if text != "" {
			content = append(content, codexContentPart{Type: textType, Text: text})
		}
		items = append(items, codexInputItem{Type: "message", Role: role, Content: content})
	}
	var toolImages []domain.ImageRef
	attachToolImages := func() {
		if len(toolImages) > 0 {
			appendMessage("user", toolContentText(toolImages), toolImages...)
			toolImages = nil
		}
	}
	appendMessage("user", request.ContextPrompt)
	for _, message := range request.History {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		if role != "tool" {
			attachToolImages()
		}
		switch role {
		case "user":
			if mode, _ := message.Metadata[domain.MessageThinkingMode].(string); mode != "" {
				items = append(items, codexInputItem{Type: codexConfigUpdate, Reasoning: &codexEffort{Effort: mode}})
			}
			before := len(items)
			appendMessage("user", message.Content, message.Images...)
			if len(items) > before {
				items[before].cacheBoundary = message.CacheBoundary
			}
			if tools := message.AddedTools(); len(tools) > 0 {
				items = append(items, codexToolAddition(tools))
			}
		case "assistant":
			if state := message.Continuation; state != nil && state.Protocol == codexContinuationProtocol {
				for _, raw := range state.Items {
					if validCodexReasoning(raw) {
						items = append(items, codexInputItem{Type: "reasoning", Raw: append(json.RawMessage(nil), raw...)})
					}
				}
			}
			appendMessage("assistant", message.Content)
			for index, call := range calls.encode(message.ToolCalls) {
				name := strings.TrimSpace(call.Function.Name)
				if name == "" {
					continue
				}
				callID := strings.TrimSpace(call.ID)
				if callID == "" {
					callID = fmt.Sprintf("call_history_%d", index)
				}
				items = append(items, codexInputItem{Type: "function_call", CallID: callID, Name: name, Arguments: call.Function.Arguments})
			}
		case "tool":
			if callID := strings.TrimSpace(message.ToolCallID); callID != "" {
				// 空結果要換成明確的文字，理由見 emptyToolResult。
				output := message.Content
				if strings.TrimSpace(output) == "" {
					output = emptyToolResult
				}
				items = append(items, codexInputItem{Type: "function_call_output", CallID: callID, Output: &output})
			} else {
				appendMessage("user", message.Content)
			}
			toolImages = append(toolImages, message.Images...)
		}
	}
	attachToolImages()
	appendMessage("user", request.UserPrompt)
	if len(items) == 0 {
		items = append(items, codexInputItem{Type: "message", Role: "user", Content: []codexContentPart{{Type: "input_text", Text: ""}}})
	}
	return items
}

func codexTools(definitions []domain.ToolDefinition) []codexTool {
	result := make([]codexTool, 0, len(definitions))
	for _, definition := range definitions {
		name := strings.TrimSpace(definition.Name)
		if name == "" {
			continue
		}
		parameters := definition.InputSchema
		if len(parameters) == 0 {
			parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		result = append(result, codexTool{Type: "function", Name: name, Description: definition.Description, Parameters: parameters})
	}
	return result
}

func codexReasoningFor(value string) *codexReasoning {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none", "minimal", "low", "medium", "high", "xhigh":
		return &codexReasoning{Effort: strings.ToLower(strings.TrimSpace(value)), Summary: "concise"}
	default:
		return nil
	}
}

func codexAccountID(token string) string {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return ""
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal(data, &claims); err != nil {
		return ""
	}
	auth, _ := claims[codexAuthClaim].(map[string]any)
	accountID, _ := auth["chatgpt_account_id"].(string)
	return strings.TrimSpace(accountID)
}
