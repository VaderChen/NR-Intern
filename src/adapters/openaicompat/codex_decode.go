package openaicompat

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

type codexCompletedResponse struct {
	ID     string            `json:"id"`
	Model  string            `json:"model"`
	Output []codexOutputItem `json:"output"`
	Usage  codexUsage        `json:"usage"`
	// ServiceTier 是上游實際採用的層級，可能與要求的不同。
	ServiceTier string `json:"service_tier"`
}

type codexOutputItem struct {
	ID        string             `json:"id,omitempty"`
	Type      string             `json:"type"`
	CallID    string             `json:"call_id,omitempty"`
	Name      string             `json:"name,omitempty"`
	Arguments string             `json:"arguments,omitempty"`
	Content   []codexContentPart `json:"content,omitempty"`
}

type codexUsage struct {
	InputTokens        int                 `json:"input_tokens"`
	InputTokensDetails cachedTokensPayload `json:"input_tokens_details"`
	OutputTokens       int                 `json:"output_tokens"`
	TotalTokens        int                 `json:"total_tokens"`
}

type codexStreamState struct {
	partials        map[int]*partialCall
	indexes         map[string]int
	arguments       map[string]string
	metadataEmitted map[string]bool
	hasToolCalls    bool
	refused         bool
	refusalParts    map[string]string
	reasoningItems  map[int]json.RawMessage
}

func decodeCodexStream(reader io.Reader, fallbackModel, requestID, clientRequestID string, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	result := domain.ModelResponse{ProviderID: "openai-codex", ProviderRequestID: requestID, Model: fallbackModel}
	state := codexStreamState{
		partials:        map[int]*partialCall{},
		indexes:         map[string]int{},
		arguments:       map[string]string{},
		metadataEmitted: map[string]bool{},
		reasoningItems:  map[int]json.RawMessage{},
		refusalParts:    map[string]string{},
	}
	var content strings.Builder
	var reasoning strings.Builder
	scanner := newStreamScanner(reader)
	var pending streamData
	eventName := ""
	sawEvent := false
	sawTerminal := false
	var proxy proxyTerminalState

	consume := func(name string, data []byte) error {
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			return nil
		}
		if string(data) == "[DONE]" {
			if err := proxy.failure(requestID, clientRequestID); err != nil {
				return err
			}
			return &ProviderError{Operation: "Codex stream read", Message: "stream ended before response.completed", RequestID: requestID, ClientRequestID: clientRequestID, Retryable: true}
		}
		var event map[string]any
		if err := json.Unmarshal(data, &event); err != nil {
			return providerStreamDecodeError("Codex stream decode", err, requestID, clientRequestID)
		}
		sawEvent = true
		eventType := firstText(stringValue(event["type"]), name)
		if response, ok := event["response"].(map[string]any); ok {
			proxy.observe(stringValue(response["model"]), stringValue(response["id"]))
		} else {
			proxy.observe("", stringValue(event["response_id"]))
		}
		if proxy.active {
			switch eventType {
			case "response.output_text.delta", "response.refusal.delta":
				proxy.add(stringValue(event["delta"]))
				return nil
			case "response.completed", "response.failed", "response.incomplete", "error":
				// 在終態取得完整原因後才分類，不因首段只有警告標題而漏掉過載。
			default:
				return nil
			}
		}
		if eventType == "response.incomplete" && codexOutputLimitReached(event) {
			// 達到輸出上限不是連線失敗：重送相同請求多半仍會達到上限。保留已產生的內容與用量，
			// 交由 Harness 以截斷的回覆處理。
			result.StopReason = "length"
			eventType = "response.completed"
		}
		switch eventType {
		case "response.created":
			return nil
		case "response.output_text.delta":
			delta := stringValue(event["delta"])
			content.WriteString(delta)
			return emitModelDelta(sink, domain.ModelEventTextDelta, delta)
		case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
			delta := stringValue(event["delta"])
			reasoning.WriteString(delta)
			return emitModelDelta(sink, domain.ModelEventThinkingDelta, delta)
		case "response.refusal.delta":
			state.refused = true
			delta := stringValue(event["delta"])
			key := codexContentKey(event)
			state.refusalParts[key] += delta
			content.WriteString(delta)
			return emitModelDelta(sink, domain.ModelEventTextDelta, delta)
		case "response.refusal.done":
			state.refused = true
			complete := stringValue(event["refusal"])
			key := codexContentKey(event)
			if strings.HasPrefix(complete, state.refusalParts[key]) {
				delta := strings.TrimPrefix(complete, state.refusalParts[key])
				state.refusalParts[key] = complete
				content.WriteString(delta)
				return emitModelDelta(sink, domain.ModelEventTextDelta, delta)
			}
			return nil
		case "response.output_item.added", "response.output_item.done":
			item, _ := event["item"].(map[string]any)
			if eventType == "response.output_item.done" {
				captureCodexReasoning(&state, intValue(event["output_index"]), item)
			}
			if !strings.EqualFold(strings.TrimSpace(stringValue(item["type"])), "function_call") {
				return nil
			}
			return consumeCodexFunctionItem(event, item, &state, sink)
		case "response.function_call_arguments.delta":
			return consumeCodexArgumentDelta(event, &state, sink)
		case "response.function_call_arguments.done":
			return consumeCodexArgumentDone(event, &state, sink)
		case "response.completed":
			if _, ok := event["response"].(map[string]any); !ok {
				return &ProviderError{Operation: "Codex stream decode", Message: "response.completed is missing its response object", RequestID: requestID, ClientRequestID: clientRequestID}
			}
			if raw := event["response"]; raw != nil {
				if response, ok := raw.(map[string]any); ok {
					if outputs, ok := response["output"].([]any); ok {
						for index, item := range outputs {
							captureCodexReasoning(&state, index, item)
						}
					}
				}
				encoded, _ := json.Marshal(raw)
				var completed codexCompletedResponse
				if err := json.Unmarshal(encoded, &completed); err != nil {
					return fmt.Errorf("decode completed Codex response: %w", err)
				}
				if completed.Model != "" {
					result.Model = completed.Model
				}
				if proxy.active {
					var complete strings.Builder
					for _, item := range completed.Output {
						for _, part := range item.Content {
							complete.WriteString(firstRawText(part.Text, part.Refusal))
						}
					}
					if complete.Len() > 0 {
						proxy.message.Reset()
						proxy.add(complete.String())
					}
					return proxy.failure(requestID, clientRequestID)
				}
				if err := consumeCodexCompleted(completed, &content, &state, sink); err != nil {
					return err
				}
				result.Usage = completed.Usage.domainUsage()
				result.Usage.Fast = isFastTier(completed.ServiceTier)
				if err := emitUsage(sink, result.Usage); err != nil {
					return err
				}
			}
			sawTerminal = true
			return nil
		case "response.failed", "response.incomplete", "error":
			return codexStreamError(eventType, event, requestID, clientRequestID)
		default:
			return nil
		}
	}

	flush := func() error {
		if len(pending) == 0 {
			eventName = ""
			return nil
		}
		err := consume(eventName, pending)
		pending = pending[:0]
		eventName = ""
		return err
	}
	for scanner.Scan() {
		line := bytes.TrimSuffix(scanner.Bytes(), []byte("\r"))
		if len(line) == 0 {
			if err := flush(); err != nil {
				return domain.ModelResponse{}, err
			}
			if sawTerminal {
				break
			}
			continue
		}
		if line[0] == ':' || pending.add(line) {
			continue
		}
		if name, found := bytes.CutPrefix(line, []byte("event:")); found {
			eventName = string(bytes.TrimSpace(name))
			continue
		}
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
			if err := consume(eventName, line); err != nil {
				return domain.ModelResponse{}, err
			}
			if sawTerminal {
				break
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return domain.ModelResponse{}, &ProviderError{Operation: "Codex stream read", Message: err.Error(), RequestID: requestID, ClientRequestID: clientRequestID, Retryable: true, Cause: err}
	}
	if err := flush(); err != nil {
		return domain.ModelResponse{}, err
	}
	if err := proxy.failure(requestID, clientRequestID); err != nil {
		return domain.ModelResponse{}, err
	}
	if !sawEvent {
		return domain.ModelResponse{}, &ProviderError{Operation: "Codex stream read", Message: "stream ended without a Responses event", RequestID: requestID, ClientRequestID: clientRequestID, Retryable: true}
	}
	if !sawTerminal {
		return domain.ModelResponse{}, &ProviderError{Operation: "Codex stream read", Message: "stream ended before response.completed", RequestID: requestID, ClientRequestID: clientRequestID, Retryable: true}
	}
	result.Content = strings.TrimSpace(content.String())
	if state.refused && result.Content == "" {
		result.Content = "上游模型拒絕此要求，未提供進一步原因。"
	}
	result.Reasoning = strings.TrimSpace(reasoning.String())
	if result.StopReason == "length" && !state.refused {
		return result, nil
	}
	if len(state.reasoningItems) > 0 {
		indexes := make([]int, 0, len(state.reasoningItems))
		for index := range state.reasoningItems {
			indexes = append(indexes, index)
		}
		sort.Ints(indexes)
		result.Continuation = &domain.ModelContinuation{Protocol: codexContinuationProtocol}
		for _, index := range indexes {
			result.Continuation.Items = append(result.Continuation.Items, state.reasoningItems[index])
		}
	}
	if state.refused {
		result.StopReason = "refusal"
		return result, nil // 拒答時不解析或派送伴隨的工具呼叫，也不觸發協定修復重試。
	}
	calls, err := finalizeCalls(state.partials)
	if err = acceptCompleteToolCalls(&result, calls, err); err != nil {
		return domain.ModelResponse{}, err
	}
	if result.StopReason != "" {
		return result, nil
	}
	if len(calls) > 0 {
		result.StopReason = "tool_calls"
	} else {
		result.StopReason = "stop"
	}
	return result, nil
}

// codexOutputLimitReached 判斷未完成的回覆是否因為達到輸出上限；其他原因（例如內容過濾）仍視為失敗。
func codexOutputLimitReached(event map[string]any) bool {
	response, _ := event["response"].(map[string]any)
	details, _ := response["incomplete_details"].(map[string]any)
	return stringValue(details["reason"]) == "max_output_tokens"
}

func codexContentKey(event map[string]any) string {
	return fmt.Sprintf("%d:%d", intValue(event["output_index"]), intValue(event["content_index"]))
}

func consumeCodexFunctionItem(event, item map[string]any, state *codexStreamState, sink ports.ModelEventSink) error {
	key := codexCallKey(event, item)
	index := state.callIndex(event, key)
	partial := state.partial(index)
	callID := firstText(stringValue(item["call_id"]), stringValue(item["id"]), key)
	name := strings.TrimSpace(stringValue(item["name"]))
	if callID != "" {
		partial.ID = callID
	}
	partial.Name = mergeName(partial.Name, name)
	if !state.metadataEmitted[key] {
		if sink != nil {
			if err := sink(domain.ModelEvent{Type: domain.ModelEventToolCallDelta, ToolCall: &domain.ToolCallDelta{Index: index, ID: partial.ID, Name: partial.Name}}); err != nil {
				return err
			}
		}
		state.metadataEmitted[key] = true
	}
	state.hasToolCalls = true
	return appendCodexArguments(index, key, stringValue(item["arguments"]), state, sink)
}

func consumeCodexArgumentDelta(event map[string]any, state *codexStreamState, sink ports.ModelEventSink) error {
	key := codexCallKey(event, nil)
	index := state.callIndex(event, key)
	delta := stringValue(event["delta"])
	if delta == "" {
		return nil
	}
	state.partial(index).Arguments.WriteString(delta)
	state.arguments[key] += delta
	state.hasToolCalls = true
	if sink == nil {
		return nil
	}
	partial := state.partial(index)
	return sink(domain.ModelEvent{Type: domain.ModelEventToolCallDelta, Delta: delta, ToolCall: &domain.ToolCallDelta{Index: index, ID: partial.ID, Name: partial.Name}})
}

func consumeCodexArgumentDone(event map[string]any, state *codexStreamState, sink ports.ModelEventSink) error {
	key := codexCallKey(event, nil)
	index := state.callIndex(event, key)
	return appendCodexArguments(index, key, stringValue(event["arguments"]), state, sink)
}

func appendCodexArguments(index int, key, complete string, state *codexStreamState, sink ports.ModelEventSink) error {
	if complete == "" {
		return nil
	}
	emitted := state.arguments[key]
	if emitted == complete {
		return nil
	}
	remaining := strings.TrimPrefix(complete, emitted)
	if emitted != "" && remaining == complete {
		return nil
	}
	state.arguments[key] = emitted + remaining
	state.partial(index).Arguments.WriteString(remaining)
	if sink == nil || remaining == "" {
		return nil
	}
	partial := state.partial(index)
	return sink(domain.ModelEvent{Type: domain.ModelEventToolCallDelta, Delta: remaining, ToolCall: &domain.ToolCallDelta{Index: index, ID: partial.ID, Name: partial.Name}})
}

func consumeCodexCompleted(completed codexCompletedResponse, content *strings.Builder, state *codexStreamState, sink ports.ModelEventSink) error {
	var completedText strings.Builder
	for index, output := range completed.Output {
		switch strings.ToLower(strings.TrimSpace(output.Type)) {
		case "message":
			for _, part := range output.Content {
				if part.Type == "output_text" {
					completedText.WriteString(part.Text)
				} else if part.Type == "refusal" {
					state.refused = true
					completedText.WriteString(part.Refusal)
				}
			}
		case "function_call":
			event := map[string]any{"item_id": output.ID, "call_id": output.CallID, "output_index": index}
			item := map[string]any{"id": output.ID, "call_id": output.CallID, "name": output.Name, "type": output.Type, "arguments": output.Arguments}
			if err := consumeCodexFunctionItem(event, item, state, sink); err != nil {
				return err
			}
		}
	}
	complete := completedText.String()
	current := content.String()
	remaining := strings.TrimPrefix(complete, current)
	if current != "" && remaining == complete {
		return nil
	}
	content.WriteString(remaining)
	return emitModelDelta(sink, domain.ModelEventTextDelta, remaining)
}

func (usage codexUsage) domainUsage() domain.Usage {
	return domain.Usage{InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens, CacheReadTokens: usage.InputTokensDetails.CachedTokens, CacheWriteTokens: usage.InputTokensDetails.CacheWriteTokens}
}

func emitModelDelta(sink ports.ModelEventSink, eventType, delta string) error {
	if sink == nil || delta == "" {
		return nil
	}
	return sink(domain.ModelEvent{Type: eventType, Delta: delta})
}

func emitUsage(sink ports.ModelEventSink, usage domain.Usage) error {
	if sink == nil || (usage.InputTokens == 0 && usage.OutputTokens == 0 && usage.TotalTokens == 0) {
		return nil
	}
	return sink(domain.ModelEvent{Type: domain.ModelEventUsage, Usage: &usage})
}

func codexStreamError(eventType string, event map[string]any, requestID, clientRequestID string) error {
	// Responses 的失敗原因位於 response.error，不是事件頂層。
	if response, ok := event["response"].(map[string]any); ok {
		event = response
	}
	message := strings.TrimSpace(stringValue(event["message"]))
	code := strings.TrimSpace(stringValue(event["code"]))
	if nested, ok := event["error"].(map[string]any); ok {
		message = firstText(message, stringValue(nested["message"]))
		code = firstText(code, stringValue(nested["code"]), stringValue(nested["type"]))
	}
	if message == "" {
		encoded, _ := json.Marshal(event)
		message = string(encoded)
	}
	return &ProviderError{Operation: "Codex stream", Code: firstText(code, eventType), Message: message, RequestID: requestID, ClientRequestID: clientRequestID, Retryable: eventType == "response.incomplete" || retryableStreamError(code, message)}
}

func codexCallKey(event, item map[string]any) string {
	if item != nil {
		if value := firstText(stringValue(item["id"]), stringValue(item["call_id"])); value != "" {
			return value
		}
	}
	return firstText(stringValue(event["item_id"]), stringValue(event["call_id"]), fmt.Sprintf("output_%d", intValue(event["output_index"])))
}

func (state *codexStreamState) callIndex(event map[string]any, key string) int {
	if index, exists := state.indexes[key]; exists {
		return index
	}
	index := intValue(event["output_index"])
	state.indexes[key] = index
	return index
}

func (state *codexStreamState) partial(index int) *partialCall {
	partial := state.partials[index]
	if partial == nil {
		partial = &partialCall{}
		state.partials[index] = partial
	}
	return partial
}

func stringValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func intValue(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case float64:
		return int(typed)
	case json.Number:
		result, _ := typed.Int64()
		return int(result)
	default:
		return 0
	}
}
