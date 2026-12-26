package openaicompat

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"AgenticService/src/domain"
)

var claudeShortReply = []string{
	`{"type":"message_start","message":{"usage":{"input_tokens":3}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"完成"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`,
	`{"type":"message_stop"}`,
}

// 連續的請求沿用連線；實際時間已超過閒置期限（例如睡眠後喚醒）就改用新連線。
func TestConnectionIsReplacedAfterSleep(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, claudeSmokeStream(claudeShortReply...))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	model, err := New(Config{BaseURL: server.URL + "/v1", APIKey: "synthetic", Model: "synthetic", UseClaude: true, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	ask := func() {
		t.Helper()
		if _, err := model.Stream(context.Background(), domain.ModelRequest{UserPrompt: "提問"}, nil); err != nil {
			t.Fatal(err)
		}
		// 回覆結尾在背景讀完後，連線才會放回閒置區。
		time.Sleep(50 * time.Millisecond)
	}
	ask()
	ask()
	if got := connections.Load(); got != 1 {
		t.Fatalf("連續請求建立 %d 條連線，預期 1", got)
	}
	model.lastExchange.Add(-int64(2 * idleConnectionLimit / time.Second))
	ask()
	if got := connections.Load(); got != 2 {
		t.Fatalf("閒置過久後共建立 %d 條連線，預期 2", got)
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

// 三種協定的讀取錯誤都要能重試；是否已送出內容由上層判斷。
func TestStreamReadErrorsAreRetryable(t *testing.T) {
	_, _, claude := decodeReply(brokenReader{}, true, false, "m", "req", nil)
	_, chat := decodeStream(brokenReader{}, "m", "req", "client", nil)
	_, codex := decodeCodexStream(brokenReader{}, "m", "req", "client", nil)
	for name, err := range map[string]error{"claude": claude, "chat": chat, "codex": codex} {
		var failure *ProviderError
		if !errors.As(err, &failure) || !failure.Retryable || failure.ProviderFailureKind() != domain.ProviderUnavailable {
			t.Errorf("%s：%v", name, err)
		}
	}
}

// 上游在串流中回報的暫時性錯誤可以重試，請求本身的錯誤不可以。
func TestClaudeStreamErrorTypes(t *testing.T) {
	for kind, retryable := range map[string]bool{
		"overloaded_error": true, "api_error": true, "timeout_error": true, "rate_limit_error": true,
		"invalid_request_error": false, "authentication_error": false,
	} {
		stream := claudeSmokeStream(`{"type":"error","error":{"type":"` + kind + `","message":"synthetic"}}`)
		_, _, err := decodeReply(strings.NewReader(stream), true, false, "m", "req", nil)
		var failure *ProviderError
		if !errors.As(err, &failure) || failure.Retryable != retryable {
			t.Errorf("%s：%v", kind, err)
		}
	}
}

// 沿用的連線在收到任何回應之前中斷時立即換新連線；新連線失敗則交給有等待時間的連線重試。
func TestStaleConnectionIsReplacedImmediately(t *testing.T) {
	chat := "data: {\"choices\":[{\"delta\":{\"content\":\"完成\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	codex := "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"完成\"}]}]}}\n\n"
	for name, protocol := range map[string]struct {
		config Config
		reply  string
	}{
		"chat":      {Config{}, chat},
		"claude":    {Config{UseClaude: true}, claudeSmokeStream(claudeShortReply...)},
		"responses": {Config{UseResponses: true}, codex},
	} {
		for _, reused := range []bool{true, false} {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if _, sent := request.Header["Idempotency-Key"]; sent {
					t.Errorf("%s：標示用的標頭不應送出", name)
				}
				if number := requests.Add(1); (number == 2) == reused && number <= 2 {
					_, _ = io.Copy(io.Discard, request.Body)
					connection, _, err := writer.(http.Hijacker).Hijack()
					if err == nil {
						_ = connection.Close()
					}
					return
				}
				writer.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(writer, protocol.reply)
			}))
			config := protocol.config
			config.BaseURL, config.APIKey, config.Model, config.MaxAttempts = server.URL+"/v1", "synthetic", "synthetic", 1
			model, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			_, first := model.Stream(context.Background(), domain.ModelRequest{UserPrompt: "提問"}, nil)
			if !reused {
				if first == nil || requests.Load() != 1 {
					t.Errorf("%s：新連線失敗時 err=%v，請求 %d", name, first, requests.Load())
				}
				server.Close()
				continue
			}
			time.Sleep(50 * time.Millisecond)
			response, second := model.Stream(context.Background(), domain.ModelRequest{UserPrompt: "提問"}, nil)
			if first != nil || second != nil || response.Content != "完成" || requests.Load() != 3 {
				t.Errorf("%s：%v、%v，回答 %q，請求 %d", name, first, second, response.Content, requests.Load())
			}
			server.Close()
		}
	}
}
