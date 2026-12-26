package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type ProviderError struct {
	Param      string
	Operation  string
	StatusCode int
	Code       string
	// DetailCode 是 Claude 另外提供的細部錯誤碼（error.details.error_code）。
	DetailCode      string
	Message         string
	RequestID       string
	ClientRequestID string
	Retryable       bool
	Cause           error
}

// 僅採用拒收錯誤中明確回報的容量。部分相容上游使用成功的 HTTP 連線傳送錯誤封包。
var contextLimitPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)exceeds the available context size\s*\((\d+) tokens\)`),
	regexp.MustCompile(`(?i)maximum context length is\s+(\d+) tokens`),
	regexp.MustCompile(`(?i)prompt is too long:.*>\s*(\d+) maximum`),
}

func (e *ProviderError) ContextWindowLimit() int {
	if e == nil {
		return 0
	}
	if status := e.status(); status != 400 && status != 413 {
		return 0
	}
	for _, pattern := range contextLimitPatterns {
		if match := pattern.FindStringSubmatch(e.Message); len(match) == 2 {
			limit, err := strconv.Atoi(match[1])
			if err == nil && limit > 0 && limit <= 100_000_000 {
				return limit
			}
		}
	}
	return 0
}

// RequestRejected 代表上游收到請求後拒絕其內容；認證、額度與暫時性錯誤不算。
func (e *ProviderError) RequestRejected() bool {
	if e == nil {
		return false
	}
	switch e.status() {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// status 是上游的狀態碼；部分相容上游以成功的連線傳送錯誤封包，狀態只在 code 欄位。
func (e *ProviderError) status() int {
	if e.StatusCode != 0 {
		return e.StatusCode
	}
	status, _ := strconv.Atoi(e.Code)
	return status
}

func (e *ProviderError) Error() string {
	if e == nil {
		return "OpenAI-compatible provider error"
	}
	parts := []string{"OpenAI-compatible provider " + firstText(e.Operation, "request") + " failed"}
	if e.StatusCode != 0 {
		parts = append(parts, fmt.Sprintf("status=%d", e.StatusCode))
	}
	if e.Code != "" {
		parts = append(parts, "code="+e.Code)
	}
	if e.RequestID != "" {
		parts = append(parts, "request_id="+e.RequestID)
	} else if e.ClientRequestID != "" {
		parts = append(parts, "client_request_id="+e.ClientRequestID)
	}
	message := strings.TrimSpace(e.Message)
	if message == "" && e.Cause != nil {
		message = e.Cause.Error()
	}
	if message != "" {
		parts = append(parts, message)
	}
	return strings.Join(parts, ": ")
}

// TemporaryProviderFailure 回報同一個請求稍後重送是否可能成功。
func (e *ProviderError) TemporaryProviderFailure() bool { return e != nil && e.Retryable }

func (e *ProviderError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ProviderFailureKind 依狀態碼與上游錯誤碼判斷失敗原因。
//
// 上游常以通用的 invalid_request_error 搭配 401 或 429，因此明確的狀態碼優先；
// 成功連線後才在串流中回報的錯誤沒有狀態碼，改看錯誤碼。
func (e *ProviderError) ProviderFailureKind() string {
	if e == nil {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(e.Code))
	status := e.StatusCode
	if status == 0 {
		status, _ = strconv.Atoi(code)
	}
	switch code {
	case "insufficient_quota", "usage_limit_reached", "billing_error":
		return domain.ProviderLimitReached
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return domain.ProviderAuthFailed
	case status == http.StatusPaymentRequired || status == http.StatusTooManyRequests:
		return domain.ProviderLimitReached
	case status == http.StatusRequestTimeout || status >= 500:
		return domain.ProviderUnavailable
	case status >= 400:
		return domain.ProviderRequestRejected
	}
	switch code {
	case "invalid_api_key", "authentication_error", "permission_denied", "permission_error":
		return domain.ProviderAuthFailed
	case "rate_limit_exceeded", "rate_limit_error":
		return domain.ProviderLimitReached
	case "invalid_request_error", "not_found_error":
		return domain.ProviderRequestRejected
	case "response.incomplete":
		// 上游有正常運作，只是輸出提早結束；不能說成服務中斷。
		return ""
	}
	switch {
	case e.Operation == "authorization" || strings.HasSuffix(e.Operation, " authorization"):
		return domain.ProviderAuthFailed
	case e.Retryable:
		return domain.ProviderUnavailable
	}
	return ""
}

type apiErrorEnvelope struct {
	Error struct {
		apiChunkError
		Param   string `json:"param"`
		Details struct {
			ErrorCode string `json:"error_code"`
		} `json:"details"`
	} `json:"error"`
}

// 錯誤碼可能是字串、數字或 null。保留數字原文，避免浮點轉換丟失精度。
func (e apiChunkError) code() string {
	if len(e.Code) > 0 {
		switch e.Code[0] {
		case '"':
			var code string
			if json.Unmarshal(e.Code, &code) == nil {
				return firstText(code, e.Type)
			}
		case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			return string(e.Code)
		}
	}
	return strings.TrimSpace(e.Type)
}

func (e apiChunkError) providerError(operation, requestID, clientRequestID string) *ProviderError {
	code := e.code()
	return &ProviderError{Operation: operation, Code: code, Message: e.Message, RequestID: requestID, ClientRequestID: clientRequestID, Retryable: retryableStreamError(code, e.Message, e.Type)}
}

// JSON 在事件中途截斷可以重試；完整但格式錯誤的事件不因重送而恢復。
func providerStreamDecodeError(operation string, cause error, requestID, clientRequestID string) error {
	var syntaxError *json.SyntaxError
	truncated := errors.Is(cause, io.ErrUnexpectedEOF) ||
		(errors.As(cause, &syntaxError) && syntaxError.Error() == "unexpected end of JSON input")
	return &ProviderError{Operation: operation, Message: cause.Error(), RequestID: requestID,
		ClientRequestID: clientRequestID, Retryable: truncated, Cause: cause}
}

func providerHTTPError(response *http.Response, clientRequestID string) (*ProviderError, time.Duration) {
	data, _ := io.ReadAll(io.LimitReader(response.Body, 256*1024))
	envelope := apiErrorEnvelope{}
	_ = json.Unmarshal(data, &envelope)
	message := strings.TrimSpace(envelope.Error.Message)
	if message == "" {
		message = strings.TrimSpace(string(data))
		if len(message) > 4_000 {
			message = message[:4_000] + "…"
		}
	}
	if envelope.Error.Param != "" {
		message = strings.TrimSpace(message + " (param: " + envelope.Error.Param + ")")
	}
	return &ProviderError{
		Operation:       "HTTP request",
		Param:           envelope.Error.Param,
		StatusCode:      response.StatusCode,
		Code:            envelope.Error.code(),
		DetailCode:      envelope.Error.Details.ErrorCode,
		Message:         message,
		RequestID:       strings.TrimSpace(response.Header.Get("X-Request-ID")),
		ClientRequestID: clientRequestID,
		Retryable:       retryableStatus(response.StatusCode),
	}, parseRetryAfter(response.Header.Get("Retry-After"))
}

// 僅對錯誤封包使用文字判斷，不能把正常回答中的「過載」當成失敗。
func retryableStreamError(code, message string, errorTypes ...string) bool {
	// 明確的永久錯誤優先，例如 code=429 但 type=insufficient_quota。
	temporary := false
	for _, value := range append(errorTypes, code) {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "invalid_api_key", "authentication_error", "permission_denied", "insufficient_quota", "invalid_request_error":
			return false
		case "server_error", "internal_server_error", "overloaded_error", "rate_limit_exceeded", "rate_limit_error", "service_unavailable":
			temporary = true
		}
	}
	if status, err := strconv.Atoi(code); err == nil && status >= 400 && status <= 599 {
		return retryableStatus(status)
	}
	if temporary {
		return true
	}
	text := strings.ToLower(message)
	// 上游自己說可以重試就照做——那是它對這次失敗性質的宣告，比我們從訊息
	// 猜測可靠。OpenAI 的通用暫時性錯誤就是這個措辭，而金鑰錯誤、額度用盡
	// 這類永久性失敗不會這樣寫。
	for _, pattern := range []string{
		"servers are currently overloaded",
		"temporarily unavailable",
		"you can retry your request",
		"an error occurred while processing your request",
	} {
		if strings.Contains(text, pattern) {
			return true
		}
	}
	return false
}

// 舊代理把失敗偽裝為成功訊息；以代理模型與保留 ID 辨識封包，
// 不掃描一般模型文字，以免引用錯誤訊息的正常回答被誤判。
func proxyTerminalError(model, id, message, requestID, clientRequestID string) error {
	if model != "load-balance-provider" || (!strings.HasPrefix(id, "chatcmpl-refusal-") && !strings.HasPrefix(id, "resp_refusal_")) {
		return nil
	}
	return &ProviderError{Operation: "upstream rejection", Message: message, RequestID: requestID, ClientRequestID: clientRequestID, Retryable: retryableStreamError("", message)}
}

// 代理識別欄位可以只出現在首個封包；錯誤原因也可能分成多個 delta。
// 確認保留身分後先收集錯誤，不輸出為模型文字；一般回答不使用內容比對。
type proxyTerminalState struct {
	model, id string
	active    bool
	message   strings.Builder
}

func (s *proxyTerminalState) observe(model, id string) {
	if s.active {
		return
	}
	s.model = firstText(model, s.model)
	s.id = firstText(id, s.id)
	s.active = proxyTerminalError(s.model, s.id, "", "", "") != nil
}

func (s *proxyTerminalState) add(message string) {
	// 錯誤本文有界；不因異常代理持續串流而無限保留。
	const maximum = 16 * 1024
	remaining := maximum - s.message.Len()
	if remaining > 0 {
		s.message.WriteString(message[:min(len(message), remaining)])
	}
}

func (s *proxyTerminalState) failure(requestID, clientRequestID string) error {
	if !s.active {
		return nil
	}
	message := firstText(s.message.String(), "上游代理回報請求失敗，但沒有提供原因。")
	return proxyTerminalError(s.model, s.id, message, requestID, clientRequestID)
}

// 529 是上游過載；520–524 是代理服務連不上或等不到後方伺服器，與 502、504 相同。各種協定都可能經由同樣的代理。
func retryableStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		520, 521, 522, 523, 524, 529:
		return true
	default:
		return false
	}
}

// 上游重啟或暫時離線需要恢復時間，毫秒級重試會在服務恢復前耗盡次數。
// 兩種模型協定共用退避規則，等待仍由呼叫端的 context 控制，不延長 Run 預算。
func providerRetryDelay(attempt int, retryAfter time.Duration) time.Duration {
	const maximum = 30 * time.Second
	if retryAfter > 0 {
		return min(retryAfter, maximum)
	}
	delay := 10 * time.Second
	for i := 1; i < attempt && delay < maximum; i++ {
		delay *= 2
	}
	return min(delay, maximum)
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		if duration := time.Until(when); duration > 0 {
			return duration
		}
	}
	return 0
}

func firstText(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// firstRawText is used for streamed text fragments. Trimming an individual
// fragment destroys spaces between reasoning deltas and produces merged words.
func firstRawText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
