package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fastProtocols 是三種協定的快速模式欄位、回報方式與拒收時的錯誤內容。
var fastProtocols = map[string]struct {
	config       Config
	field        string
	value        string
	fast, normal string
	refusal      string
}{
	"claude": {Config{UseClaude: true}, "speed", "fast",
		claudeStream("fast"), claudeStream("standard"),
		`{"type":"error","error":{"type":"invalid_request_error","message":"speed: 'fast' is not supported on this model"}}`},
	"claude_json": {Config{UseClaude: true, DisableStreaming: true}, "speed", "fast",
		claudeAnswer("fast"), claudeAnswer("standard"),
		`{"type":"error","error":{"type":"invalid_request_error","message":"Fast mode is not available for this model"}}`},
	"chat": {Config{StreamIncludeUsage: true}, "service_tier", "priority",
		chatStream("priority"), chatStream("default"),
		`{"error":{"message":"Invalid value","type":"invalid_request_error","param":"service_tier"}}`},
	"chat_json": {Config{DisableStreaming: true}, "service_tier", "priority",
		chatAnswer("priority"), chatAnswer("default"),
		`{"error":{"message":"Invalid service_tier argument","type":"invalid_request_error"}}`},
	"responses": {Config{UseResponses: true}, "service_tier", "priority",
		responsesStream("priority"), responsesStream("default"),
		`{"error":{"message":"Invalid value","type":"invalid_request_error","param":"service_tier"}}`},
}

func claudeStream(speed string) string {
	return `data: {"type":"message_start","message":{"type":"message","usage":{"input_tokens":3,"output_tokens":1,"speed":"` + speed + `"}}}` + "\n\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}` + "\n\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n\n" +
		`data: {"type":"message_stop"}` + "\n\n"
}

func claudeAnswer(speed string) string {
	return `{"type":"message","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2,"speed":"` + speed + `"}}`
}

func chatStream(tier string) string {
	return `data: {"id":"c","service_tier":"` + tier + `","choices":[{"index":0,"delta":{"content":"OK"},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"id":"c","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n\ndata: [DONE]\n\n"
}

func chatAnswer(tier string) string {
	return `{"id":"c","service_tier":"` + tier + `","choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
}

func responsesStream(tier string) string {
	return `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"OK"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"r","status":"completed","service_tier":"` + tier + `","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}` + "\n\n"
}

type fastServer struct {
	model *Model
	// speeds 是各次請求帶的速度欄位，沒有時為空字串。
	speeds []string
	// refuse 回傳非零狀態碼時拒收這次請求。
	refuse func(speed string, header http.Header) (int, string)
}

func newFastServer(t *testing.T, protocol string, enabled, official bool, attempts int) *fastServer {
	t.Helper()
	wire := fastProtocols[protocol]
	fixture := &fastServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		speed, _ := body[wire.field].(string)
		fixture.speeds = append(fixture.speeds, speed)
		if fixture.refuse != nil {
			if status, content := fixture.refuse(speed, w.Header()); status != 0 {
				w.WriteHeader(status)
				io.WriteString(w, content)
				return
			}
		}
		if speed != "" {
			io.WriteString(w, wire.fast)
			return
		}
		io.WriteString(w, wire.normal)
	}))
	t.Cleanup(server.Close)
	config := wire.config
	config.BaseURL, config.Model, config.MaxAttempts, config.FastMode = server.URL, "synthetic", attempts, enabled
	m, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	if m.fast.enabled {
		t.Fatal("相容端點不應啟用快速模式")
	}
	m.officialClaude, m.officialOpenAI, m.fast.enabled = official, official, official && enabled
	fixture.model = m
	return fixture
}

func (f *fastServer) send(t *testing.T) (domain.Usage, string) {
	t.Helper()
	var notices strings.Builder
	response, err := f.model.Stream(context.Background(), domain.ModelRequest{SystemPrompt: "指示", History: []domain.Message{{Role: "user", Content: "題目"}}}, func(event domain.ModelEvent) error {
		if event.Type == domain.ModelEventProgress {
			notices.WriteString(event.Delta)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "OK" || response.Usage.Total() != 5 {
		t.Errorf("回覆不符：%+v", response)
	}
	return response.Usage, notices.String()
}

func TestFastModeRequestsAndReportsTheSpeed(t *testing.T) {
	for protocol, wire := range fastProtocols {
		for name, test := range map[string]struct{ enabled, official, fast bool }{
			"開啟":   {true, true, true},
			"關閉":   {false, true, false},
			"相容端點": {true, false, false},
		} {
			f := newFastServer(t, protocol, test.enabled, test.official, 1)
			usage, notice := f.send(t)
			want := ""
			if test.fast {
				want = wire.value
			}
			if len(f.speeds) != 1 || f.speeds[0] != want || usage.Fast != test.fast || notice != "" {
				t.Errorf("%s %s：要求 %q、實際快速 %v、說明 %q", protocol, name, f.speeds, usage.Fast, notice)
			}
		}
	}
}

func TestFastModeOnlyOnOfficialEndpoints(t *testing.T) {
	for endpoint, test := range map[string]struct {
		config Config
		want   bool
	}{
		"https://api.anthropic.com/v1":        {Config{UseClaude: true}, true},
		"https://api.openai.com/v1":           {Config{}, true},
		"https://api.openai.com/v1/responses": {Config{UseResponses: true}, true},
		"https://proxy.example.com/v1":        {Config{UseClaude: true}, false},
		"http://127.0.0.1:1234/v1":            {Config{}, false},
	} {
		for _, enabled := range []bool{true, false} {
			test.config.BaseURL, test.config.Model, test.config.FastMode = endpoint, "synthetic", enabled
			m, err := New(test.config)
			if err != nil {
				t.Fatal(err)
			}
			if m.fast.active("synthetic") != (test.want && enabled) {
				t.Errorf("%s（設定 %v）：快速模式不符", endpoint, enabled)
			}
		}
	}
}

// 不支援的模型只會被拒收一次，之後直接使用一般速度；其他模型不受影響。
func TestFastModeRemembersUnsupportedModels(t *testing.T) {
	for protocol, wire := range fastProtocols {
		f := newFastServer(t, protocol, true, true, 1)
		f.refuse = func(speed string, _ http.Header) (int, string) {
			if speed != "" {
				return http.StatusBadRequest, wire.refusal
			}
			return 0, ""
		}
		usage, notice := f.send(t)
		if usage.Fast || !strings.Contains(notice, "一般速度") {
			t.Errorf("%s：快速 %v、說明 %q", protocol, usage.Fast, notice)
		}
		if _, notice = f.send(t); notice != "" {
			t.Errorf("%s：不應重複說明 %q", protocol, notice)
		}
		if len(f.speeds) != 3 || f.speeds[0] != wire.value || f.speeds[1]+f.speeds[2] != "" {
			t.Errorf("%s：各次請求的速度 %q", protocol, f.speeds)
		}
		if !f.model.fast.active("other") {
			t.Errorf("%s：其他模型不應停用", protocol)
		}
	}
}

// 與速度無關的拒收不可誤判，否則使用者開啟的設定會無故失效。
func TestFastModeKeepsUnrelatedErrors(t *testing.T) {
	for protocol := range fastProtocols {
		f := newFastServer(t, protocol, true, true, 1)
		f.refuse = func(string, http.Header) (int, string) {
			return http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"messages: at least one message is required"}}`
		}
		_, err := f.model.Stream(context.Background(), domain.ModelRequest{History: []domain.Message{{Role: "user", Content: "題目"}}}, nil)
		if err == nil || len(f.speeds) != 1 || !f.model.fast.active("synthetic") {
			t.Errorf("%s：應直接回報錯誤：%v，請求 %q", protocol, err, f.speeds)
		}
	}
}

func TestClaudeFastModeOutOfCapacity(t *testing.T) {
	limited := func(times, status int, retryAfter string) func(string, http.Header) (int, string) {
		return func(speed string, header http.Header) (int, string) {
			if speed == "" || times == 0 {
				return 0, ""
			}
			times--
			if retryAfter != "" {
				header.Set("Retry-After", retryAfter)
			}
			switch status {
			case http.StatusOK: // 連線成功後才在串流中回報。
				return status, `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n\n"
			case 529:
				return status, "<html>overloaded</html>"
			}
			return status, `{"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed the limit"}}`
		}
	}
	for name, test := range map[string]struct {
		attempts int
		refuse   func(string, http.Header) (int, string)
		speeds   string
		paused   bool
	}{
		"等待很短時維持快速":  {2, limited(1, 429, "1"), "fast,fast", false},
		"重試後仍受限":     {2, limited(9, 429, "1"), "fast,fast,", true},
		"等待較久時改用一般":  {2, limited(9, 429, "60"), "fast,", true},
		"沒有說明等待多久":   {2, limited(9, 429, ""), "fast,", true},
		"上游過載":       {2, limited(9, 529, ""), "fast,", true},
		"串流中回報過載":    {2, limited(9, 200, ""), "fast,", true},
		"只有一次機會仍能完成": {1, limited(9, 429, "1"), "fast,", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFastServer(t, "claude", true, true, test.attempts)
			f.refuse = test.refuse
			if usage, _ := f.send(t); usage.Fast == test.paused {
				t.Errorf("實際快速 = %v", usage.Fast)
			}
			if got := strings.Join(f.speeds, ","); got != test.speeds {
				t.Errorf("各次請求的速度 %q，應為 %q", got, test.speeds)
			}
			if f.model.fast.active("synthetic") == test.paused {
				t.Errorf("暫停 = %v", !test.paused)
			}
		})
	}
}

// 改用一般速度後仍受限時照原本的方式回報，不可一再重送。
func TestFastModeStopsWhenStandardSpeedIsLimitedToo(t *testing.T) {
	for protocol, want := range map[string]string{"claude": "fast,", "chat": "priority", "responses": "priority"} {
		f := newFastServer(t, protocol, true, true, 1)
		f.refuse = func(string, http.Header) (int, string) {
			return http.StatusTooManyRequests, `{"error":{"message":"limited","type":"rate_limit_error","code":"rate_limit_error"}}`
		}
		_, err := f.model.Stream(context.Background(), domain.ModelRequest{History: []domain.Message{{Role: "user", Content: "題目"}}}, nil)
		if got := strings.Join(f.speeds, ","); err == nil || got != want {
			t.Errorf("%s：各次請求 %q，應為 %q：%v", protocol, got, want, err)
		}
	}
}

// OpenAI 的兩種速度共用速率限制，受限時照原本的方式等待重試，不改變使用者的選擇。
func TestOpenAIFastModeKeepsTierWhenRateLimited(t *testing.T) {
	for _, protocol := range []string{"chat", "responses"} {
		f := newFastServer(t, protocol, true, true, 2)
		first := true
		f.refuse = func(_ string, header http.Header) (int, string) {
			if !first {
				return 0, ""
			}
			first = false
			header.Set("Retry-After", "1")
			return http.StatusTooManyRequests, `{"error":{"message":"Rate limit reached","type":"tokens","code":"rate_limit_exceeded"}}`
		}
		if usage, _ := f.send(t); !usage.Fast || strings.Join(f.speeds, ",") != "priority,priority" {
			t.Errorf("%s：快速 %v，各次請求 %q", protocol, usage.Fast, f.speeds)
		}
	}
}

func TestFastModePauseEnds(t *testing.T) {
	f := fastMode{enabled: true}
	f.pause("m", time.Second)
	if remaining := time.Until(f.resume["m"]); f.active("m") || remaining < fastModePause-time.Minute || remaining > fastModePause {
		t.Fatalf("至少應暫停 %v，實際 %v", fastModePause, remaining)
	}
	if f.pause("m", time.Hour); time.Until(f.resume["m"]) < 59*time.Minute {
		t.Fatal("上游要求更久時應照上游的時間")
	}
	if f.resume["m"] = time.Now().Add(-time.Second); !f.active("m") {
		t.Fatal("期滿後應恢復快速模式")
	}
}
