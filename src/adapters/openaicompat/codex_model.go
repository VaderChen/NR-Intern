package openaicompat

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/providerauth"
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (m *Model) streamCodex(ctx context.Context, request domain.ModelRequest, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	modelName := strings.TrimSpace(request.Model)
	if modelName == "" {
		modelName = m.defaultModel
	}
	original, listed, thinking := request.History, request.Tools, request.ThinkingMode
	encoded := m.codexItems.take(request.SessionID)
	var cachePoints []string
	calls := callEncoder{previous: encoded.calls}
	unreadableImages := map[string]bool{}
	build := func() (*requestBody, []codexInputItem, error) {
		// 憑證範圍或模型改變後，不能把舊的加密狀態送給新實例。
		request.History = original
		request.History = append([]domain.Message(nil), m.omitImages(request, modelName, unreadableImages)...)
		for i := range request.History {
			if !m.replaysContinuation(request.History[i].Continuation, codexContinuationProtocol, modelName) {
				request.History[i].Continuation = nil
			}
		}
		request.Tools, request.ThinkingMode = listed, thinking
		m.prepareCodexUpdates(&request, modelName)
		calls.restart()
		payload, err := buildCodexRequest(request, modelName, &calls)
		if err != nil {
			return nil, nil, err
		}
		if m.authMode != "oauth" {
			// 自訂端點的模型 ID 區分大小寫，不套用 Codex 帳號的正規化。
			payload.Model = modelName
		}
		if m.choosesCachePoints(modelName) {
			payload.PromptCacheKey = ""
		}
		payload.ServiceTier = m.serviceTier(modelName)
		if m.marksCachePoints(modelName) {
			cachePoints = payload.markCachePoints()
		}
		var body *requestBody
		if body, encoded, err = payload.encode(encoded); err != nil {
			return nil, nil, fmt.Errorf("encode Codex Responses request: %w", err)
		}
		body.embedImages(ctx, request)
		return body, payload.Input, nil
	}
	body, input, err := build()
	if err != nil {
		return domain.ModelResponse{}, err
	}
	// 理由同 Chat 路徑：失敗不一定以 4xx 的形式出現，所以不等失敗才記。
	m.logger.Info("provider request shape",
		"protocol", "codex-responses",
		"model", modelName,
		"session_id", request.SessionID,
		"items", len(input),
		"shape", recentShape(describeCodexInput(input, loggedShapeStart(len(input)))))

	var lastErr error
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
		result, retryAfter, attemptErr := m.executeCodexAttempt(ctx, body, modelName, request.SessionID, input, attemptSink)
		if attemptErr == nil {
			if result.Continuation != nil {
				result.Continuation.Scope = m.continuationScope
				result.Continuation.Model = modelName
			}
			if len(result.ToolCalls) > 0 {
				encoded.calls = calls.current
				m.codexItems.keep(request.SessionID, encoded)
			}
			return result, nil
		}
		lastErr = attemptErr
		if ctx.Err() != nil {
			return domain.ModelResponse{}, ctx.Err()
		}
		if m.unreadableImages(ctx, attemptErr, request, unreadableImages) {
			if body, input, err = build(); err != nil {
				return domain.ModelResponse{}, err
			}
			attempt--
			continue
		}
		rejected := ""
		if !emittedModelOutput {
			if rejected = m.leaveFastMode(attemptErr, modelName, body, retryAfter, attempt == m.maxAttempts); rejected == "" {
				rejected = m.rejectImages(attemptErr, modelName, request.History)
			}
		}
		if rejected != "" {
			if sink != nil {
				if err := sink(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: rejected}); err != nil {
					return domain.ModelResponse{}, err
				}
			}
			if body, input, err = build(); err != nil {
				return domain.ModelResponse{}, err
			}
			attempt--
			continue
		}
		if !emittedModelOutput && rejectsContinuation(attemptErr) && m.rejectContinuations(original, modelName, codexContinuationProtocol) {
			m.logger.Warn("provider rejected reasoning state; resending without it", "protocol", "codex-responses", "model", modelName, "session_id", request.SessionID)
			if body, input, err = build(); err != nil {
				return domain.ModelResponse{}, err
			}
			// 上游已拒收此請求，移除狀態後重送不扣除連線重試額度。
			attempt--
			continue
		}
		if !emittedModelOutput && (m.rejectCodexUpdate(attemptErr, modelName, input) || m.rejectCachePoints(attemptErr, modelName, cachePoints)) {
			if body, input, err = build(); err != nil {
				return domain.ModelResponse{}, err
			}
			attempt--
			continue
		}
		providerErr := &ProviderError{}
		if !errors.As(attemptErr, &providerErr) || !providerErr.Retryable || emittedModelOutput || attempt == m.maxAttempts {
			return domain.ModelResponse{}, attemptErr
		}
		if sink != nil {
			if err := sink(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: fmt.Sprintf("LLM 連線暫時失敗，準備第 %d/%d 次嘗試", attempt+1, m.maxAttempts)}); err != nil {
				return domain.ModelResponse{}, err
			}
		}
		retryAfter = providerRetryDelay(attempt, retryAfter)
		m.logger.Warn("retrying Codex provider request",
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

// input 只在 4xx 時用來組出結構摘要：上游回報的是索引（input[40].output），
// 光看索引無從得知那一項是什麼。
func (m *Model) executeCodexAttempt(ctx context.Context, body *requestBody, modelName, sessionID string, input []codexInputItem, sink ports.ModelEventSink) (domain.ModelResponse, time.Duration, error) {
	clientRequestID := domain.NewID("llmreq")
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, nil)
	if err != nil {
		return domain.ModelResponse{}, 0, err
	}
	body.attach(httpRequest)
	for name, value := range m.extraHeaders {
		httpRequest.Header.Set(name, value)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "text/event-stream")
	httpRequest.Header.Set("User-Agent", "NR-Intern/codex")
	httpRequest.Header.Set("X-Client-Request-Id", clientRequestID)
	if m.authMode == "oauth" {
		httpRequest.Header.Set("OpenAI-Beta", "responses=experimental")
		httpRequest.Header.Set("Originator", providerauth.DefaultOriginator)
		if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
			httpRequest.Header.Set("session_id", sessionID)
		}
	}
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
	// 帳號配額只採用專用唯讀 API，避免不同模型回應的 Header 覆寫帳號快照。
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		providerErr, retryAfter := providerHTTPError(response, clientRequestID)
		// 4xx 多半是請求本體的結構問題，而上游只回報索引（input[40].output）。
		// 把結構摘要記下來，下次就不必靠推論還原第 N 項是什麼。
		if response.StatusCode >= 400 && response.StatusCode < 500 && m.logger != nil && len(input) > 0 {
			m.logger.Warn("codex request rejected",
				"status", response.StatusCode,
				"client_request_id", clientRequestID,
				"input_shape", DescribeCodexInput(input))
		}
		return domain.ModelResponse{}, retryAfter, providerErr
	}
	requestID := strings.TrimSpace(response.Header.Get("X-Request-ID"))
	result, err := decodeCodexStream(bufio.NewReader(response.Body), modelName, requestID, clientRequestID, sink)
	return result, 0, err
}
