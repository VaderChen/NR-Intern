package openaicompat

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// 快速模式由使用者在 Provider 設定開啟：官方端點以較高的單價換取較快的輸出，模型與能力不變。
// Claude 使用 speed，OpenAI 使用 service_tier；相容服務可能忽略這些欄位，因此只對官方端點生效。
//
// 依據：https://platform.claude.com/docs/en/build-with-claude/fast-mode
// 與 https://developers.openai.com/api/docs/guides/fast-mode

const (
	claudeFastSpeed = "fast"
	openAIFastTier  = "priority"
	// Claude 的兩種速度不共用提示快取：等待很短時維持快速模式，比改用一般速度重算整段提示划算；
	// 改用一般速度之後則維持一段時間，避免來回切換而一再重算。
	fastModeWait  = 5 * time.Second
	fastModePause = 10 * time.Minute
)

type fastMode struct {
	enabled     bool
	mu          sync.Mutex
	unsupported map[string]bool      // 明確拒收快速模式的模型。
	resume      map[string]time.Time // 暫停使用快速模式的模型與恢復時間。
}

// active 判斷這個模型目前能否使用快速模式。
func (f *fastMode) active(model string) bool {
	if !f.enabled {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.unsupported[model] && !time.Now().Before(f.resume[model])
}

func (f *fastMode) reject(model string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unsupported == nil {
		f.unsupported = map[string]bool{}
	}
	f.unsupported[model] = true
}

func (f *fastMode) pause(model string, duration time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resume == nil {
		f.resume = map[string]time.Time{}
	}
	f.resume[model] = time.Now().Add(max(duration, fastModePause))
}

// serviceTier 回傳 OpenAI 請求的 service_tier；空字串代表沿用專案設定。
func (m *Model) serviceTier(model string) string {
	if m.fast.active(model) {
		return openAIFastTier
	}
	return ""
}

func officialAPI(endpoint string, claude bool) bool {
	if claude {
		return isOfficialClaude(endpoint)
	}
	return isOfficialOpenAI(endpoint)
}

func isFastTier(tier string) bool { return tier == openAIFastTier || tier == "fast" }

// leaveFastMode 在快速模式的請求失敗時決定是否改用一般速度重送，並回傳給使用者的說明；空字串代表不切換。
// wait 是上游要求的等待時間，last 表示連線重試次數已用完。
func (m *Model) leaveFastMode(err error, model string, body *requestBody, wait time.Duration, last bool) string {
	var providerErr *ProviderError
	if body == nil || !body.fast || !errors.As(err, &providerErr) {
		return ""
	}
	message := strings.ToLower(providerErr.Message)
	switch providerErr.StatusCode {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusUnprocessableEntity:
		field := "service_tier"
		if m.useClaude {
			field = "speed"
		}
		// 訊息已包含上游指出的參數名稱。
		if !strings.Contains(message, field) && !strings.Contains(message, "fast mode") && !strings.Contains(message, "fast-mode") {
			return ""
		}
		m.fast.reject(model)
		m.logger.Warn("provider rejected fast mode; resending at standard speed", "model", model, "status", providerErr.StatusCode)
		return "此模型目前不能使用快速模式，已改用一般速度。"
	}
	// OpenAI 的兩種速度共用速率限制，超過快速模式的額度時由上游自行降速，改用一般速度沒有幫助。
	limited := providerErr.StatusCode == http.StatusTooManyRequests || providerErr.StatusCode == 529 ||
		providerErr.Code == "rate_limit_error" || providerErr.Code == "overloaded_error"
	if !m.useClaude || !limited || !last && wait > 0 && wait <= fastModeWait {
		return ""
	}
	m.fast.pause(model, wait)
	m.logger.Warn("fast mode is out of capacity; resending at standard speed", "model", model, "status", providerErr.StatusCode, "retry_after_ms", wait.Milliseconds())
	return "快速模式的額度或容量暫時不足，已改用一般速度。"
}
