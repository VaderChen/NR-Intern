package openaicompat

import (
	"AgenticService/src/domain"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 訊息執行緒由使用者在 Provider 設定開啟：上游暫時保留對話，之後的每一步只送出新增的訊息，
// 不必重新上傳並處理整段對話。計價、速率限制與提示快取都和原本相同，快取斷點仍由這裡標記。
//
// 上游只把對話放在記憶體，最後一次使用後最多一小時刪除；是否允許由使用者決定，因此預設關閉。
// 這裡不保存對話內容，只記住上一則回覆的 ID 與摘要：下一次請求的開頭與上次相同、中間那則就是上次的回覆，
// 才能接續；其餘情況一律送出整段對話，結果與沒有執行緒時相同。
//
// 依據：https://platform.claude.com/docs/en/build-with-claude/message-threads

const (
	claudeThreadsBeta = "message-threads-2026-08-12"
	// claudeThreadLifetime 之後上游可能已刪除執行緒，直接送出整段對話比先失敗一次再重送快。
	claudeThreadLifetime = 5 * time.Minute
	// claudeThreadRefusal 是上游無法保存某段對話時，停用執行緒的時間。
	claudeThreadRefusal = time.Hour
	claudeThreadLimit   = 256
)

type claudeThreads struct {
	enabled  bool
	rejected atomic.Bool // 上游不接受執行緒，例如組織的設定不允許。
	mu       sync.Mutex
	sessions map[string]claudeThread
}

// claudeThread 是一個對話目前可以接續的位置。
type claudeThread struct {
	// id 是上一則回覆的 ID；空白代表沒有可以接續的執行緒。
	id string
	// prefix 是產生那則回覆的請求摘要，reply 是回覆的摘要，fixed 是整個執行緒都不能改變的設定。
	prefix       string
	reply, fixed [sha256.Size]byte
	// used 是實際時間（Unix 秒）；單調時鐘在系統睡眠時不會前進。
	used int64
	// rebuilt 代表上次無法接續而重新建立，之後還沒有成功接續過；這時又無法接續，就以 refused 停用這個對話的執行緒。
	rebuilt, refused bool
}

func (t claudeThread) expired(now int64) bool {
	lifetime := claudeThreadLifetime
	if t.refused {
		lifetime = claudeThreadRefusal
	}
	return now-t.used > int64(lifetime/time.Second)
}

// find 回傳對話目前的執行緒；active 為 false 代表這次請求不使用執行緒。
// 壓縮摘要等一次性的請求不會有下一步，也不能取代主要對話的位置。
func (t *claudeThreads) find(request domain.ModelRequest) (thread claudeThread, active bool) {
	if !t.enabled || t.rejected.Load() || request.SessionID == "" || request.Metadata["phase"] != nil {
		return claudeThread{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	thread = t.sessions[request.SessionID]
	if thread.expired(time.Now().Unix()) {
		delete(t.sessions, request.SessionID)
		return claudeThread{}, true
	}
	return thread, !thread.refused
}

func (t *claudeThreads) store(sessionID string, thread claudeThread) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = map[string]claudeThread{}
	}
	thread.used = time.Now().Unix()
	if _, found := t.sessions[sessionID]; !found && len(t.sessions) >= claudeThreadLimit {
		oldest := ""
		for id, value := range t.sessions {
			if oldest == "" || value.used < t.sessions[oldest].used {
				oldest = id
			}
		}
		delete(t.sessions, oldest)
	}
	t.sessions[sessionID] = thread
}

func (t *claudeThreads) forget(sessionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, sessionID)
}

// claudeThreadUse 記錄一份請求本文如何使用執行緒；prefix 與 fixed 在回覆完成後用來建立下一個位置。
type claudeThreadUse struct {
	claudeThread
	// continues 代表這份本文只有新增的訊息。
	continues bool
}

// keepThread 在回覆完成後記住位置。上游不保存被截斷的工具呼叫，拒答的那一輪也不能接續。
func (m *Model) keepThread(sessionID string, body *requestBody, reply claudeReply, result domain.ModelResponse) {
	if body.thread == nil {
		return
	}
	if reply.id == "" || reply.dropped || result.StopReason != "stop" && result.StopReason != "tool_calls" {
		m.threads.forget(sessionID)
		return
	}
	thread := body.thread.claudeThread
	thread.id, thread.reply = reply.id, claudeReplyDigest(result.Content, encodeToolCalls(result.ToolCalls, true))
	thread.rebuilt = thread.rebuilt && !body.thread.continues
	m.threads.store(sessionID, thread)
}

// leaveThread 在上游不接受執行緒時決定是否改送整段對話。這些錯誤都在模型開始之前發生，不計費。
func (m *Model) leaveThread(err *ProviderError, sessionID string, body *requestBody) bool {
	if body == nil || body.thread == nil || err.StatusCode != http.StatusBadRequest && err.StatusCode != http.StatusNotFound {
		return false
	}
	unsupported := err.DetailCode == "thread_unsupported_request"
	if body.thread.continues {
		if err.ContextWindowLimit() > 0 {
			return false // 與執行緒無關，由 Harness 縮短對話。
		}
		// 除了執行緒過期，新增的內容也可能無法加入已保存的對話；整段重送才能分辨是不是內容本身的問題。
		if body.thread.rebuilt || unsupported {
			m.threads.store(sessionID, claudeThread{refused: true})
		} else {
			m.threads.store(sessionID, claudeThread{rebuilt: true})
		}
		m.logger.Info("provider could not continue the message thread; resending the conversation", "session_id", sessionID, "code", err.DetailCode, "rebuilt", body.thread.rebuilt)
		return true
	}
	if !unsupported && !strings.HasPrefix(err.Message, "thread") && !strings.Contains(err.Message, claudeThreadsBeta) {
		return false
	}
	m.threads.rejected.Store(true)
	m.logger.Warn("provider does not accept message threads; sending whole conversations", "session_id", sessionID, "code", err.DetailCode)
	return true
}

// claudeReplyDigest 辨識一則回覆的文字與工具呼叫。Harness 改寫過回覆時摘要不同，就不能沿用上游保存的版本。
func claudeReplyDigest(text string, calls []toolCall) (sum [sha256.Size]byte) {
	digest := sha256.New()
	write := func(value []byte) {
		fmt.Fprintf(digest, "%d:", len(value))
		digest.Write(value)
	}
	text = strings.TrimSpace(text)
	fmt.Fprintf(digest, "%d:", len(text))
	io.WriteString(digest, text)
	for _, call := range calls {
		write([]byte(call.ID))
		write([]byte(call.Function.Name))
		write(call.Function.raw)
	}
	digest.Sum(sum[:0])
	return sum
}
