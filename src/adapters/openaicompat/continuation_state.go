package openaicompat

import (
	"AgenticService/src/domain"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const (
	claudeContinuationProtocol = "claude-messages"
	codexContinuationProtocol  = "responses"
)

// continuationScopeFor 產生續接狀態的憑證範圍。
//
// 範圍原本每次建立 Model 都重新產生，重啟服務或只是調整 Provider 設定後，
// 舊的思考區塊就全部不再回送：模型失去先前的推理，提示快取也從第一個思考區塊起
// 全部失效。端點與憑證沒有改變時，範圍應維持相同；任何一項改變仍視為不同範圍。
//
// 範圍會隨訊息寫入對話紀錄並出現在 API 與匯出檔，因此以安裝專屬的金鑰做 HMAC，
// 不能從中推測 API key。沒有金鑰，或 OAuth 帳號可能在執行中切換時，維持每次重新產生。
func continuationScopeFor(config Config, authMode, endpoint string) string {
	if len(config.ContinuationKey) == 0 || authMode == "oauth" {
		return domain.NewID("provider_state")
	}
	mac := hmac.New(sha256.New, config.ContinuationKey)
	write := func(value string) { fmt.Fprintf(mac, "%d:%s", len(value), value) }
	write(endpoint)
	write(strings.TrimSpace(config.APIKey))
	names := make([]string, 0, len(config.ExtraHeaders))
	for name := range config.ExtraHeaders {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		// 額外標頭可能帶有組織或另一組憑證。
		write(name)
		write(config.ExtraHeaders[name])
	}
	return "provider_state_" + hex.EncodeToString(mac.Sum(nil)[:16])
}

// replaysContinuation 判斷續接狀態是否屬於目前的憑證範圍、模型與協定，且未被上游拒收過。
func (m *Model) replaysContinuation(state *domain.ModelContinuation, protocol, model string) bool {
	if state == nil || m.continuationScope == "" || state.Scope != m.continuationScope || state.Model != model || state.Protocol != protocol {
		return false
	}
	if !m.hasRejectedContinuations.Load() {
		return true
	}
	_, rejected := m.rejectedContinuations.Load(continuationDigest(state))
	return !rejected
}

// rejectContinuations 記下這份歷史中不能再回送的續接狀態；沒有可移除的狀態時回傳 false，
// 呼叫端不應重送相同請求。紀錄只留在記憶體，重啟後最多再被拒收一次。
func (m *Model) rejectContinuations(history []domain.Message, model string, protocols ...string) bool {
	found := false
	for index := range history {
		state := history[index].Continuation
		if slices.ContainsFunc(protocols, func(protocol string) bool { return m.replaysContinuation(state, protocol, model) }) {
			m.rejectedContinuations.Store(continuationDigest(state), struct{}{})
			found = true
		}
	}
	if found {
		m.hasRejectedContinuations.Store(true)
	}
	return found
}

func continuationDigest(state *domain.ModelContinuation) [sha256.Size]byte {
	digest := sha256.New()
	io.WriteString(digest, state.PrefixHash)
	for _, item := range state.Items {
		fmt.Fprintf(digest, "%d:", len(item))
		digest.Write(item)
	}
	return [sha256.Size]byte(digest.Sum(nil))
}

// rejectsContinuation 辨識上游拒收思考狀態的錯誤。
//
// Claude 的這類錯誤只有通用的 invalid_request_error，官方文件指明須比對訊息；
// Responses 則有專屬錯誤碼。
func rejectsContinuation(err error) bool {
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusBadRequest {
		return false
	}
	if providerErr.Code == "invalid_encrypted_content" {
		return true
	}
	message := providerErr.Message
	return strings.Contains(message, "thinking") && (strings.Contains(message, "Invalid `signature`") || strings.Contains(message, "bound to a different conversation"))
}

func isOfficialOpenAI(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	return err == nil && strings.EqualFold(parsed.Hostname(), "api.openai.com")
}
