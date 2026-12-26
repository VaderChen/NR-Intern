package domain

import "errors"

var (
	ErrInvalidInput = errors.New("invalid input")
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
	ErrCanceled     = errors.New("canceled")
	// ErrProviderProtocol 表示 Provider 有回應，但未遵循 Harness 所需的原生協定。
	// 這類錯誤無法靠重送相同 Run 修復，必須調整 Provider、模型或代理轉換器。
	ErrProviderProtocol = errors.New("provider protocol incompatible")
	// ErrNativeToolsUnavailable 表示上游已拒收原生工具請求，Harness 可改用文字工具協定。
	ErrNativeToolsUnavailable = errors.New("provider rejected native tool protocol")
	// ErrDeferredToolsUnavailable 表示上游已拒收延後載入的工具宣告，Harness 可改為直接列出工具。
	ErrDeferredToolsUnavailable = errors.New("provider rejected deferred tool loading")
)

// Provider 失敗的原因分類，直接作為 Run 的錯誤碼。
//
// 這些失敗處理方式各不相同：金鑰要改設定、額度要等待或更換、請求被拒要換模型或參數、
// 服務中斷則稍後再試。全部回報同一個錯誤碼時，畫面與 API 使用者只能解析英文訊息。
const (
	ProviderAuthFailed           = "provider_auth_failed"
	ProviderLimitReached         = "provider_limit_reached"
	ProviderRequestRejected      = "provider_request_rejected"
	ProviderUnavailable          = "provider_unavailable"
	ProviderProtocolIncompatible = "provider_protocol_incompatible"
)

// ProviderFailure 由 Provider Adapter 的錯誤實作；無法判斷原因時回傳空字串。
type ProviderFailure interface {
	error
	ProviderFailureKind() string
}

// ClassifyProviderFailure 從錯誤鏈取出 Provider 失敗分類；不是 Provider 失敗時回傳空字串。
func ClassifyProviderFailure(err error) string {
	if errors.Is(err, ErrProviderProtocol) {
		return ProviderProtocolIncompatible
	}
	var failure ProviderFailure
	if errors.As(err, &failure) {
		return failure.ProviderFailureKind()
	}
	return ""
}
