package openaicompat

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (m *Model) Stream(ctx context.Context, request domain.ModelRequest, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	if m == nil || m.client == nil {
		return domain.ModelResponse{}, fmt.Errorf("OpenAI-compatible model is unavailable")
	}
	if m.useResponses {
		return m.streamCodex(ctx, request, sink)
	}
	modelName := strings.TrimSpace(request.Model)
	if modelName == "" {
		modelName = m.defaultModel
	}
	declared := request.Tools
	listTools := func() {
		if request.Tools = declared; !m.addsTools(modelName) {
			request.Tools = listedTools(request)
		}
	}
	listTools()
	streaming := !m.disableStreaming
	original, unreadableImages := request.History, map[string]bool{}
	request.History = m.omitImages(request, modelName, nil)
	var chatItems encodedItems[chatMessage]
	var claudeItems encodedItems[claudeMessage]
	calls := callEncoder{raw: m.useClaude}
	if m.useClaude {
		claudeItems = m.claudeItems.take(request.SessionID)
		calls.previous = claudeItems.calls
	} else {
		chatItems = m.chatItems.take(request.SessionID)
		calls.previous = chatItems.calls
	}
	payload := chatRequest{
		MaxTokens:       m.configuredOutputTokenLimit(modelName),
		Model:           modelName,
		Messages:        m.messages(request, &calls),
		Tools:           functionTools(request.Tools),
		Stream:          streaming,
		ReasoningEffort: strings.TrimSpace(request.ThinkingMode),
		PromptCacheKey:  m.promptCacheKey(request.SessionID, modelName),
	}
	var cachePoints []string
	if m.marksCachePoints(modelName) {
		cachePoints = markCachePoints(payload.Messages)
	}
	// rebuild 在上游拒收圖片或快取點、或圖片無法讀取時，重新組出訊息。
	rebuild := func() {
		request.History = original
		request.History = m.omitImages(request, modelName, unreadableImages)
		calls.restart()
		payload.Messages, cachePoints = m.messages(request, &calls), nil
		if m.marksCachePoints(modelName) {
			cachePoints = markCachePoints(payload.Messages)
		}
	}
	_, usesCompletionTokens := m.completionTokenModels.Load(modelName)
	if usesCompletionTokens {
		payload.MaxCompletionTokens, payload.MaxTokens = payload.MaxTokens, 0
	}
	_, toolsRequireNoReasoning := m.toolReasoningNoneModels.Load(modelName)
	_, noneRejected := m.rejectedNoReasoningModels.Load(modelName)
	if noneRejected && strings.EqualFold(payload.ReasoningEffort, domain.ThinkingModeNone) {
		payload.ReasoningEffort = ""
	}
	usingToolReasoningFallback := !noneRejected && toolsRequireNoReasoning && len(payload.Tools) > 0
	if usingToolReasoningFallback {
		payload.ReasoningEffort = domain.ThinkingModeNone
	}
	toolChoice := strings.ToLower(strings.TrimSpace(request.ToolChoice))
	if toolChoice != "" && toolChoice != "auto" && toolChoice != "required" && toolChoice != "none" {
		return domain.ModelResponse{}, fmt.Errorf("invalid tool choice %q: expected auto, required, or none", request.ToolChoice)
	}
	if len(payload.Tools) == 0 && toolChoice != "" && toolChoice != "none" {
		return domain.ModelResponse{}, fmt.Errorf("tool choice %q requires at least one tool definition", toolChoice)
	}
	if len(payload.Tools) > 0 && !m.omitToolChoice {
		if toolChoice == "" {
			toolChoice = "auto"
		}
		payload.ToolChoice = toolChoice
	}
	if streaming && m.streamIncludeUsage {
		payload.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	var body *requestBody
	var prefixHash string
	// reply 是上游暫停的回覆已收到的部分，pauses 是接續的次數。
	var reply claudeReply
	pauses := 0
	encode := func() (err error) {
		if m.useClaude {
			messages := payload.Messages
			if pauses > 0 {
				messages = append(slices.Clip(messages), chatMessage{Role: "assistant", paused: reply.blocks})
			}
			body, prefixHash, claudeItems, err = m.encodeClaudeRequest(request, messages, modelName, streaming, claudeItems)
		} else {
			payload.ServiceTier = m.serviceTier(modelName)
			body, chatItems, err = payload.encode(chatItems)
		}
		if err != nil {
			return fmt.Errorf("encode chat completion request: %w", err)
		}
		body.embedImages(ctx, request)
		body.reply = reply
		return nil
	}
	if err := encode(); err != nil {
		return domain.ModelResponse{}, err
	}
	if m.useClaude && strings.EqualFold(strings.TrimSpace(request.ThinkingMode), domain.ThinkingModeNone) && sink != nil {
		if err := sink(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: "Claude 模型不一定支援關閉思考，已使用最低 effort（low）；未強制停用模型思考。"}); err != nil {
			return domain.ModelResponse{}, err
		}
	}
	// 每一次請求都留下結構摘要（只有形狀，沒有內容）。不做成「失敗才記」，
	// 是因為失敗不一定看得出來：實測遇過中間的相容代理把上游的 400 包成
	// 200 加一段錯誤文字，Harness 判定為一次成功的回答，事後也就沒有任何
	// 線索可查。一行約 150 位元組，日誌緩衝有 512KB，代價可以忽略。
	protocol := "chat"
	if m.useClaude {
		protocol = "claude-messages"
	}
	m.logger.Info("provider request shape",
		"protocol", protocol,
		"model", modelName,
		"session_id", request.SessionID,
		"messages", len(payload.Messages),
		"shape", recentShape(describeChatMessages(payload.Messages, loggedShapeStart(len(payload.Messages)))))

	var lastErr error
	var changedToolReasoning bool
	for attempt := 1; attempt <= m.maxAttempts; attempt++ {
		emittedModelOutput := false
		attemptSink := sink
		if sink != nil {
			attemptSink = func(event domain.ModelEvent) error {
				if err := sink(event); err != nil {
					return err
				}
				if observableModelOutput(event.Type) {
					emittedModelOutput = true
				}
				return nil
			}
		}
		result, retryAfter, attemptErr := m.executeAttempt(ctx, body, request.SessionID, prefixHash, modelName, streaming, attemptSink)
		if attemptErr == nil {
			if payload.MaxCompletionTokens > 0 && !usesCompletionTokens {
				m.completionTokenModels.Store(modelName, true)
			}
			if changedToolReasoning {
				m.toolReasoningNoneModels.Store(modelName, true)
			}
			if result.StopReason == claudePaused {
				// 上游暫停了執行時間較長的搜尋；原樣送回已收到的內容，讓它繼續同一則回覆。
				pauses++
				reply = body.reply
				reply.last = pauses >= claudePauseLimit
				if err := encode(); err != nil {
					return domain.ModelResponse{}, err
				}
				attempt = 0
				continue
			}
			if len(result.ToolCalls) > 0 {
				// 還有下一步：它的歷史以這一次的訊息開頭。
				chatItems.calls, claudeItems.calls = calls.current, calls.current
				m.chatItems.keep(request.SessionID, chatItems)
				m.claudeItems.keep(request.SessionID, claudeItems)
			}
			return result, nil
		}
		lastErr = attemptErr
		if ctx.Err() != nil {
			return domain.ModelResponse{}, ctx.Err()
		}
		if m.unreadableImages(ctx, attemptErr, request, unreadableImages) {
			rebuild()
			if err := encode(); err != nil {
				return domain.ModelResponse{}, err
			}
			attempt--
			continue
		}
		providerErr := &ProviderError{}
		if errors.As(attemptErr, &providerErr) {
			m.observeContextLimit(modelName, providerErr.ContextWindowLimit())
			if m.useClaude && !emittedModelOutput && m.leaveThread(providerErr, request.SessionID, body) {
				if err := encode(); err != nil {
					return domain.ModelResponse{}, err
				}
				// 上游尚未處理這次請求，改送整段對話不扣除連線重試額度。
				attempt--
				continue
			}
			rejected := ""
			if !emittedModelOutput {
				rejected = m.leaveFastMode(providerErr, modelName, body, retryAfter, attempt == m.maxAttempts)
				if rejected == "" {
					rejected = m.rejectSearch(providerErr, body)
				}
				if rejected == "" {
					rejected = m.rejectImages(providerErr, modelName, request.History)
				}
			}
			if rejected != "" {
				if sink != nil {
					if err := sink(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: rejected}); err != nil {
						return domain.ModelResponse{}, err
					}
				}
				rebuild()
				if err := encode(); err != nil {
					return domain.ModelResponse{}, err
				}
				// 上游已拒收此請求，移除圖片或改用一般速度後重送不扣除連線重試額度。
				attempt--
				continue
			}
			if m.useClaude && !emittedModelOutput && rejectsContinuation(providerErr) && m.rejectContinuations(request.History, modelName, claudeContinuationProtocol, claudeContentProtocol) {
				m.logger.Warn("provider rejected thinking blocks; resending without them", "protocol", protocol, "model", modelName, "session_id", request.SessionID)
				if err := encode(); err != nil {
					return domain.ModelResponse{}, err
				}
				// 上游已拒收此請求，移除思考後重送不扣除連線重試額度。
				attempt--
				continue
			}
			if m.useClaude && !emittedModelOutput && m.rejectClaudeUpdate(providerErr, modelName, body) {
				listTools()
				if err := encode(); err != nil {
					return domain.ModelResponse{}, err
				}
				// 上游已拒收此請求，改用請求層級的設定重送不扣除連線重試額度。
				attempt--
				continue
			}
			if !emittedModelOutput && m.rejectDeferredTools(providerErr, modelName, request.Tools) {
				// 工具清單與歷史中的引用都要重建，由 Harness 重新組出請求。
				return domain.ModelResponse{}, fmt.Errorf("%w: %w", domain.ErrDeferredToolsUnavailable, providerErr)
			}
			if !emittedModelOutput && m.rejectCachePoints(providerErr, modelName, cachePoints) {
				rebuild()
				if err := encode(); err != nil {
					return domain.ModelResponse{}, err
				}
				// 上游已拒收此請求，移除標記後重送不扣除連線重試額度。
				attempt--
				continue
			}
			if !m.useClaude && !emittedModelOutput {
				progress := ""
				useCompletionTokens := payload.MaxTokens > 0 && providerErr.rejectedChatParameter("max_tokens") && providerErr.Code == "unsupported_parameter"
				switch {
				case useCompletionTokens:
					payload.MaxCompletionTokens, payload.MaxTokens = payload.MaxTokens, 0
				case strings.EqualFold(payload.ReasoningEffort, domain.ThinkingModeNone) && providerErr.rejectsChatReasoningNone():
					m.rejectedNoReasoningModels.Store(modelName, true)
					noneRejected = true
					if changedToolReasoning || usingToolReasoningFallback {
						m.rejectNativeTools(modelName, request.ThinkingMode)
						return domain.ModelResponse{}, fmt.Errorf("%w: %w", domain.ErrNativeToolsUnavailable, providerErr)
					}
					payload.ReasoningEffort = ""
					progress = "上游拒絕關閉 Thinking，將以模型預設思考程度重送。"
				case len(payload.Tools) > 0 && providerErr.rejectsChatToolsWithReasoning():
					if noneRejected || strings.EqualFold(payload.ReasoningEffort, domain.ThinkingModeNone) {
						m.rejectNativeTools(modelName, request.ThinkingMode)
						return domain.ModelResponse{}, fmt.Errorf("%w: %w", domain.ErrNativeToolsUnavailable, providerErr)
					}
					changedToolReasoning = true
					payload.ReasoningEffort = domain.ThinkingModeNone
					progress = "上游拒絕函式工具與目前 Thinking 的組合，正在嘗試以 none 重送。"
				}
				if useCompletionTokens || progress != "" {
					if sink != nil && progress != "" {
						if err := sink(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: progress}); err != nil {
							return domain.ModelResponse{}, err
						}
					}
					if err := encode(); err != nil {
						return domain.ModelResponse{}, err
					}
					// 上游已拒收此請求。相容性調整不扣除原有的連線重試額度。
					attempt--
					continue
				}
			}
			// 相同工具文法與請求重送並不能修復上游取樣器的狀態錯誤。
			if !m.useClaude && len(payload.Tools) > 0 && (providerErr.Code == "500" || providerErr.StatusCode == 500) {
				detail := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(providerErr.Message), "got exception:"))
				if strings.HasPrefix(detail, "Unexpected empty grammar stack after accepting piece:") {
					providerErr.Retryable = false
				}
			}
		}
		if !errors.As(attemptErr, &providerErr) || !providerErr.Retryable || emittedModelOutput || attempt == m.maxAttempts {
			return domain.ModelResponse{}, attemptErr
		}
		if sink != nil {
			if err := sink(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: fmt.Sprintf("LLM 連線暫時失敗，準備第 %d/%d 次嘗試", attempt+1, m.maxAttempts)}); err != nil {
				return domain.ModelResponse{}, err
			}
		}
		retryAfter = providerRetryDelay(attempt, retryAfter)
		m.logger.Warn("retrying provider request",
			"attempt", attempt,
			"max_attempts", m.maxAttempts,
			"retry_after_ms", retryAfter.Milliseconds(),
			"status", providerErr.StatusCode,
			"code", providerErr.Code,
			"provider_request_id", providerErr.RequestID,
		)
		timer := time.NewTimer(retryAfter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return domain.ModelResponse{}, ctx.Err()
		case <-timer.C:
		}
		if sink != nil {
			if err := sink(domain.ModelEvent{Type: domain.ModelEventProgress}); err != nil {
				return domain.ModelResponse{}, err
			}
		}
	}
	return domain.ModelResponse{}, lastErr
}

// rejectNativeTools 記住這個模型在這個思考程度下不接受原生工具，下一個 Run 不必再送一次必定被拒絕的請求。
// 只在程序內有效；修改 Provider 設定會建立新的 Model，重新判斷。
func (m *Model) rejectNativeTools(model, thinking string) {
	thinking = strings.TrimSpace(thinking)
	m.limitsMu.Lock()
	defer m.limitsMu.Unlock()
	if !slices.Contains(m.textToolThinking[model], thinking) {
		if m.textToolThinking == nil {
			m.textToolThinking = map[string][]string{}
		}
		// 已交給 Capabilities 的切片不可就地修改。
		m.textToolThinking[model] = append(slices.Clone(m.textToolThinking[model]), thinking)
	}
}

func (err *ProviderError) rejectedChatParameter(name string) bool {
	return err.StatusCode == http.StatusBadRequest && err.Param == name
}

func (err *ProviderError) rejectsChatReasoningNone() bool {
	return err.rejectedChatParameter("reasoning_effort") && err.Code == "unsupported_value" &&
		strings.Contains(strings.ToLower(err.Message), "does not support 'none'")
}

func (err *ProviderError) rejectsChatToolsWithReasoning() bool {
	return err.rejectedChatParameter("reasoning_effort") &&
		(err.Code == "invalid_request_error" || err.Code == "unsupported_parameter") &&
		strings.Contains(strings.ToLower(err.Message), "function tools with reasoning_effort are not supported")
}

// observableModelOutput 判斷這個事件是否讓重試變得不安全。
//
// 文字、思考與工具參數都已進入事件紀錄；重送會造成無法去重的片段。
func observableModelOutput(eventType string) bool {
	switch eventType {
	case domain.ModelEventTextDelta, domain.ModelEventThinkingDelta, domain.ModelEventToolCallDelta:
		return true
	default:
		return false
	}
}

func (m *Model) executeAttempt(ctx context.Context, body *requestBody, sessionID, prefixHash, modelName string, streaming bool, sink ports.ModelEventSink) (domain.ModelResponse, time.Duration, error) {
	clientRequestID := domain.NewID("llmreq")
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, nil)
	if err != nil {
		return domain.ModelResponse{}, 0, err
	}
	body.attach(httpRequest)
	for name, value := range m.extraHeaders {
		httpRequest.Header.Set(name, value)
	}
	if body.beta != "" {
		// 使用者自訂的 beta 功能一併保留。
		custom := httpRequest.Header.Get("anthropic-beta")
		httpRequest.Header.Set("anthropic-beta", strings.TrimPrefix(custom+","+body.beta, ","))
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "text/event-stream, application/json")
	httpRequest.Header.Set("User-Agent", "AgenticService/openai-compatible")
	httpRequest.Header.Set("X-Client-Request-Id", clientRequestID)
	if err := m.applyAuthorization(ctx, httpRequest); err != nil {
		return domain.ModelResponse{}, 0, &ProviderError{
			Operation:       "authorization",
			Message:         err.Error(),
			ClientRequestID: clientRequestID,
			Retryable:       false,
			Cause:           err,
		}
	}
	defer m.exchanged()
	response, err := m.send(httpRequest)
	if err != nil {
		return domain.ModelResponse{}, 0, &ProviderError{
			Operation:       "connection",
			Message:         err.Error(),
			ClientRequestID: clientRequestID,
			Retryable:       ctx.Err() == nil,
			Cause:           err,
		}
	}
	defer response.Body.Close()
	m.captureClaudeRateLimits(response.Header, modelName, response.StatusCode)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		providerErr, retryAfter := providerHTTPError(response, clientRequestID)
		if m.useClaude {
			providerErr.Operation = "Claude Messages"
			providerErr.RequestID = response.Header.Get("request-id")
		}
		return domain.ModelResponse{}, retryAfter, providerErr
	}
	requestID := strings.TrimSpace(response.Header.Get("X-Request-ID"))
	if m.useClaude {
		requestID = response.Header.Get("request-id")
		reply := body.reply // 失敗後會以同一份本文重試，成功才寫回。
		result, err := decodeClaude(response.Body, streaming && !strings.Contains(response.Header.Get("Content-Type"), "application/json"), body.thread != nil, modelName, requestID, &reply, sink)
		if err == nil && result.Continuation != nil {
			result.Continuation.Scope = m.continuationScope
			result.Continuation.Model = modelName
			result.Continuation.PrefixHash = prefixHash
		}
		if err == nil {
			m.keepThread(sessionID, body, reply, result)
			body.reply = reply
		}
		return result, 0, err
	}
	reader := bufio.NewReader(response.Body)
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	if responseIsJSON(reader, contentType, streaming) {
		result, err := decodeJSONResponse(reader, modelName, requestID, clientRequestID, sink)
		return result, 0, err
	}
	result, err := decodeStream(reader, modelName, requestID, clientRequestID, sink)
	return result, 0, err
}

func responseIsJSON(reader *bufio.Reader, contentType string, streaming bool) bool {
	if !streaming {
		return true
	}
	data, err := reader.Peek(64)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return false
	}
	trimmed := bytes.TrimSpace(data)
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		return false
	}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		text := string(trimmed)
		if strings.Contains(text, `"delta"`) || strings.Contains(text, `chat.completion.chunk`) {
			return false
		}
		return true
	}
	return strings.Contains(contentType, "application/json")
}

// 模型目錄的最大能力不是使用者要求的輸出量；未設定時保持上游預設。
func (m *Model) configuredOutputTokenLimit(model string) int {
	limit := m.maxOutputTokens
	if value, ok := m.modelLimits[model]; ok && value.MaxOutputTokens > 0 {
		limit = value.MaxOutputTokens
	}
	if maximum := m.Capabilities(model).MaxOutputTokens; maximum > 0 && limit > maximum {
		limit = maximum
	}
	return limit
}
