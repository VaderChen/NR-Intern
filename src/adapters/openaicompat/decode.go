package openaicompat

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

func decodeStream(reader io.Reader, fallbackModel, requestID, clientRequestID string, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	result := domain.ModelResponse{ProviderID: "openai-compatible", ProviderRequestID: requestID, Model: fallbackModel}
	var content strings.Builder
	var reasoning strings.Builder
	var taggedStream taggedThinkingStream
	var proxy proxyTerminalState
	partials := map[int]*partialCall{}
	scanner := newStreamScanner(reader)
	var event streamData
	sawChunk := false
	sawTerminal := false
	sawDone := false

	consume := func(data []byte) error {
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			return nil
		}
		if string(data) == "[DONE]" {
			sawTerminal = true
			sawDone = true
			return nil
		}
		var chunk streamChunk
		if err := json.Unmarshal(data, &chunk); err != nil {
			return providerStreamDecodeError("chat stream decode", err, requestID, clientRequestID)
		}
		sawChunk = true
		if chunk.Error != nil {
			return chunk.Error.providerError("stream", requestID, clientRequestID)
		}
		if chunk.Model != "" {
			result.Model = chunk.Model
		}
		result.Usage = chunk.Usage.domainUsage(result.Usage)
		if chunk.ServiceTier != "" {
			result.Usage.Fast = isFastTier(chunk.ServiceTier)
		}
		proxy.observe(chunk.Model, chunk.ID)
		for _, choice := range chunk.Choices {
			delta := contentText(choice.Delta.Content)
			if delta == "" {
				delta = choice.Delta.Refusal
			}
			if proxy.active {
				proxy.add(delta)
				if choice.FinishReason != nil {
					return proxy.failure(requestID, clientRequestID)
				}
				continue
			}
			if delta != "" {
				content.WriteString(delta)
				if sink != nil {
					for _, fragment := range taggedStream.Push(delta, false) {
						eventType := domain.ModelEventTextDelta
						if fragment.Thinking {
							eventType = domain.ModelEventThinkingDelta
						}
						if err := sink(domain.ModelEvent{Type: eventType, Delta: fragment.Text}); err != nil {
							return err
						}
					}
				} else {
					taggedStream.Push(delta, false)
				}
			}
			if thinking := firstRawText(choice.Delta.ReasoningContent, choice.Delta.Reasoning); thinking != "" {
				reasoning.WriteString(thinking)
				if sink != nil {
					if err := sink(domain.ModelEvent{Type: domain.ModelEventThinkingDelta, Delta: thinking}); err != nil {
						return err
					}
				}
			}
			for _, call := range choice.Delta.ToolCalls {
				partial := partials[call.Index]
				if partial == nil {
					partial = &partialCall{}
					partials[call.Index] = partial
				}
				if call.ID != "" {
					partial.ID = call.ID
				}
				partial.Name = mergeName(partial.Name, call.Function.Name)
				partial.Arguments.WriteString(call.Function.Arguments)
				if sink != nil {
					if err := sink(domain.ModelEvent{
						Type:     domain.ModelEventToolCallDelta,
						Delta:    call.Function.Arguments,
						ToolCall: &domain.ToolCallDelta{Index: call.Index, ID: partial.ID, Name: partial.Name},
					}); err != nil {
						return err
					}
				}
			}
			if choice.FinishReason != nil {
				result.StopReason = *choice.FinishReason
				sawTerminal = true
			}
		}
		return nil
	}

	for scanner.Scan() {
		line := bytes.TrimSuffix(scanner.Bytes(), []byte("\r"))
		if len(line) == 0 {
			if err := consume(event); err != nil {
				return domain.ModelResponse{}, err
			}
			event = event[:0]
			// finish_reason 後仍可能有 usage；只有 [DONE] 才停止讀取。
			if sawDone {
				break
			}
			continue
		}
		if line[0] == ':' || event.add(line) {
			continue
		}
		// 部分相容服務回傳 newline-delimited JSON，而不是完整 SSE 欄位。
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
			if err := consume(line); err != nil {
				return domain.ModelResponse{}, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return domain.ModelResponse{}, &ProviderError{Operation: "stream read", Message: err.Error(), RequestID: requestID, ClientRequestID: clientRequestID, Retryable: true, Cause: err}
	}
	if err := consume(event); err != nil {
		return domain.ModelResponse{}, err
	}
	if err := proxy.failure(requestID, clientRequestID); err != nil {
		return domain.ModelResponse{}, err
	}
	if !sawChunk {
		return domain.ModelResponse{}, &ProviderError{Operation: "stream read", Message: "stream ended without a completion chunk", RequestID: requestID, ClientRequestID: clientRequestID, Retryable: true}
	}
	if !sawTerminal {
		return domain.ModelResponse{}, &ProviderError{Operation: "stream read", Message: "stream ended before [DONE] or finish_reason", RequestID: requestID, ClientRequestID: clientRequestID, Retryable: true}
	}
	if sink != nil {
		for _, fragment := range taggedStream.Push("", true) {
			eventType := domain.ModelEventTextDelta
			if fragment.Thinking {
				eventType = domain.ModelEventThinkingDelta
			}
			if err := sink(domain.ModelEvent{Type: eventType, Delta: fragment.Text}); err != nil {
				return domain.ModelResponse{}, err
			}
		}
	} else {
		taggedStream.Push("", true)
	}
	if sink != nil && (result.Usage.TotalTokens > 0 || result.Usage.InputTokens > 0 || result.Usage.OutputTokens > 0) {
		usage := result.Usage
		if err := sink(domain.ModelEvent{Type: domain.ModelEventUsage, Usage: &usage}); err != nil {
			return domain.ModelResponse{}, err
		}
	}
	taggedContent, taggedReasoning, _ := splitTaggedThinking(content.String())
	result.Content = taggedContent
	result.Reasoning = mergeReasoning(reasoning.String(), taggedReasoning)
	if result.StopReason == "length" {
		return result, nil
	}
	calls, err := finalizeCalls(partials)
	if err = acceptCompleteToolCalls(&result, calls, err); err != nil {
		return domain.ModelResponse{}, err
	}
	if len(calls) > 0 && result.StopReason == "" {
		result.StopReason = "tool_calls"
	}
	if result.StopReason == "" {
		result.StopReason = "stop"
	}
	return result, nil
}

func decodeJSONResponse(reader io.Reader, fallbackModel, requestID, clientRequestID string, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	var response jsonResponse
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()
	if err := decoder.Decode(&response); err != nil {
		return domain.ModelResponse{}, &ProviderError{Operation: "JSON decode", Message: err.Error(), RequestID: requestID, ClientRequestID: clientRequestID, Retryable: errors.Is(err, io.ErrUnexpectedEOF), Cause: err}
	}
	if response.Error != nil {
		return domain.ModelResponse{}, response.Error.providerError("JSON response", requestID, clientRequestID)
	}
	if len(response.Choices) == 0 {
		return domain.ModelResponse{}, fmt.Errorf("chat completion response contains no choices")
	}
	choice := response.Choices[0]
	rawContent := contentText(choice.Message.Content)
	if rawContent == "" {
		rawContent = choice.Message.Refusal
	}
	content, taggedReasoning, _ := splitTaggedThinking(rawContent)
	if err := proxyTerminalError(response.Model, response.ID, rawContent, requestID, clientRequestID); err != nil {
		return domain.ModelResponse{}, err
	}
	reasoning := mergeReasoning(firstText(choice.Message.ReasoningContent, choice.Message.Reasoning), taggedReasoning)
	if sink != nil && reasoning != "" {
		if err := sink(domain.ModelEvent{Type: domain.ModelEventThinkingDelta, Delta: reasoning}); err != nil {
			return domain.ModelResponse{}, err
		}
	}
	if sink != nil && content != "" {
		if err := sink(domain.ModelEvent{Type: domain.ModelEventTextDelta, Delta: content}); err != nil {
			return domain.ModelResponse{}, err
		}
	}
	toolResult := domain.ModelResponse{StopReason: choice.FinishReason}
	if toolResult.StopReason != "length" {
		calls, err := decodeToolCalls(choice.Message.ToolCalls)
		if err = acceptCompleteToolCalls(&toolResult, calls, err); err != nil {
			return domain.ModelResponse{}, err
		}
	}
	calls := toolResult.ToolCalls
	if sink != nil {
		for index, call := range calls {
			encoded, _ := json.Marshal(call.Arguments)
			if err := sink(domain.ModelEvent{
				Type:     domain.ModelEventToolCallDelta,
				Delta:    string(encoded),
				ToolCall: &domain.ToolCallDelta{Index: index, ID: call.ID, Name: call.Name},
			}); err != nil {
				return domain.ModelResponse{}, err
			}
		}
	}
	modelName := response.Model
	if modelName == "" {
		modelName = fallbackModel
	}
	stopReason := toolResult.StopReason
	if stopReason == "" && len(calls) > 0 {
		stopReason = "tool_calls"
	}
	if stopReason == "" {
		stopReason = "stop"
	}
	usage := response.Usage.domainUsage(domain.Usage{Fast: isFastTier(response.ServiceTier)})
	if sink != nil && (usage.TotalTokens > 0 || usage.InputTokens > 0 || usage.OutputTokens > 0) {
		value := usage
		if err := sink(domain.ModelEvent{Type: domain.ModelEventUsage, Usage: &value}); err != nil {
			return domain.ModelResponse{}, err
		}
	}
	return domain.ModelResponse{
		ProviderID:        "openai-compatible",
		ProviderRequestID: requestID,
		Model:             modelName,
		Content:           strings.TrimSpace(content),
		Reasoning:         strings.TrimSpace(reasoning),
		ToolCalls:         calls,
		StopReason:        stopReason,
		Usage:             usage,
	}, nil
}
