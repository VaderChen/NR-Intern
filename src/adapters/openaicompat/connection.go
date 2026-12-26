package openaicompat

import (
	"net/http"
	"time"
)

// idleConnectionLimit 是閒置連線可以沿用的時間。
const idleConnectionLimit = 90 * time.Second

// send 送出模型請求。net/http 以單調時鐘計算閒置時間，而電腦睡眠時單調時鐘會暫停：喚醒後沿用的連線
// 可能早已失效，最久要等到回應標頭逾時才會重試。因此另以實際時間判斷，超過期限就改用新連線。
// 仍有回覆在傳輸的連線不受影響。
func (m *Model) send(request *http.Request) (*http.Response, error) {
	if last := m.lastExchange.Load(); last > 0 && time.Since(time.Unix(last, 0)) > idleConnectionLimit {
		m.client.CloseIdleConnections()
	}
	// 工具執行期間連線閒置，上游或中間的代理可能剛好關閉它。沿用的連線在收到任何回應之前就中斷時，讓 net/http
	// 立刻換新連線重送，不必等待連線重試的間隔；新連線失敗不在此列。長度為零的項目只作標示，不會送出標頭。
	if _, exists := request.Header["Idempotency-Key"]; !exists {
		request.Header["Idempotency-Key"] = []string{}
	}
	return m.client.Do(request)
}

// exchanged 記下與上游通訊結束的時刻。
func (m *Model) exchanged() { m.lastExchange.Store(time.Now().Unix()) }
