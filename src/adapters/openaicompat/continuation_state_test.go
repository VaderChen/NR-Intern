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
)

func continuationTestScope(t *testing.T, change func(*Config)) string {
	t.Helper()
	config := Config{UseClaude: true, BaseURL: "https://example.invalid/v1", APIKey: "synthetic-key", Model: "m", ContinuationKey: []byte("installation-key")}
	if change != nil {
		change(&config)
	}
	model, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	return model.continuationScope
}

// 重啟或調整無關設定後範圍必須相同；端點與憑證任何一項改變都要換範圍。
func TestContinuationScopeFollowsCredentials(t *testing.T) {
	base := continuationTestScope(t, nil)
	if strings.Contains(base, "synthetic-key") {
		t.Fatal("範圍識別碼不可包含 API key")
	}
	for name, change := range map[string]func(*Config){
		"重新建立": nil,
		"模型":   func(c *Config) { c.Model = "other" },
		"輸出上限": func(c *Config) { c.MaxOutputTokens = 1000 },
		"歷史上限": func(c *Config) { c.MaxHistoryCharacters = 1000 },
	} {
		if continuationTestScope(t, change) != base {
			t.Errorf("%s 不應改變範圍", name)
		}
	}
	for name, change := range map[string]func(*Config){
		"API key": func(c *Config) { c.APIKey = "another-key" },
		"端點":      func(c *Config) { c.BaseURL = "https://other.invalid/v1" },
		"標頭":      func(c *Config) { c.ExtraHeaders = map[string]string{"X-Organization": "a"} },
		"安裝金鑰":    func(c *Config) { c.ContinuationKey = []byte("another-installation") },
		"沒有金鑰":    func(c *Config) { c.ContinuationKey = nil },
	} {
		if continuationTestScope(t, change) == base {
			t.Errorf("%s 改變後仍使用相同範圍", name)
		}
	}
	oauth := func(c *Config) {
		c.UseClaude, c.AuthMode = false, "oauth"
		c.TokenSource = func(context.Context) (string, error) { return "synthetic", nil }
	}
	if continuationTestScope(t, oauth) == continuationTestScope(t, oauth) {
		t.Error("OAuth 帳號可能切換，不可沿用範圍")
	}
}

// 上游拒收思考區塊時移除後重送一次，之後不再送出同一批區塊；其他 400 不重送。
func TestClaudeRecoversFromRejectedThinking(t *testing.T) {
	var bodies []string
	message := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(data), "synthetic-signature") || strings.Contains(message, "max_tokens") {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": message}})
			return
		}
		io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"完成"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	defer server.Close()
	newRequest := func(m *Model) domain.ModelRequest {
		base := domain.ModelRequest{SystemPrompt: "系統", UserPrompt: "查詢", Model: "m"}
		_, hash, _, err := m.encodeClaudeRequest(base, m.messages(base, nil), "m", false, encodedItems[claudeMessage]{})
		if err != nil {
			t.Fatal(err)
		}
		return domain.ModelRequest{SystemPrompt: "系統", Model: "m", History: []domain.Message{
			{Role: "user", Content: "查詢"},
			{Role: "assistant", Content: "回答", Continuation: &domain.ModelContinuation{Protocol: claudeContinuationProtocol, Scope: m.continuationScope, Model: "m", PrefixHash: hash,
				Items: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"","signature":"synthetic-signature"}`)}}},
		}, UserPrompt: "繼續"}
	}
	for _, text := range []string{
		"messages.1.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation. Remove the block.",
		"messages.1.content.0: Invalid `signature` in `thinking` block",
	} {
		m, err := New(Config{UseClaude: true, BaseURL: server.URL + "/v1", APIKey: "k", Model: "m", DisableStreaming: true, MaxAttempts: 1, ContinuationKey: []byte("k")})
		if err != nil {
			t.Fatal(err)
		}
		bodies, message = nil, text
		request := newRequest(m)
		if response, err := m.Stream(context.Background(), request, nil); err != nil || response.Content != "完成" || len(bodies) != 2 {
			t.Fatalf("未移除思考後重送：%v，請求 %d 次", err, len(bodies))
		}
		if !strings.Contains(bodies[1], "回答") || request.History[1].Continuation == nil {
			t.Fatal("重送時遺失對話，或改動了呼叫端的紀錄")
		}
		if _, err := m.Stream(context.Background(), request, nil); err != nil || len(bodies) != 3 {
			t.Fatalf("已拒收的思考不應再送出：%v，請求 %d 次", err, len(bodies))
		}
	}
	m, err := New(Config{UseClaude: true, BaseURL: server.URL + "/v1", APIKey: "k", Model: "m", DisableStreaming: true, MaxAttempts: 1, ContinuationKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	bodies, message = nil, "max_tokens is too large"
	if _, err := m.Stream(context.Background(), newRequest(m), nil); err == nil || len(bodies) != 1 {
		t.Fatalf("與思考無關的錯誤不應重送：%v，請求 %d 次", err, len(bodies))
	}
}

func TestResponsesRecoversFromRejectedReasoning(t *testing.T) {
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if strings.Contains(string(data), "synthetic-state") {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"The encrypted content could not be verified.","type":"invalid_request_error","code":"invalid_encrypted_content"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"完成"}]}],"usage":{"input_tokens":100,"output_tokens":2,"total_tokens":102,"input_tokens_details":{"cached_tokens":60,"cache_write_tokens":30}}}}`+"\n\n")
	}))
	defer server.Close()
	m, err := New(Config{UseResponses: true, BaseURL: server.URL + "/v1", APIKey: "k", Model: "m", MaxAttempts: 1, ContinuationKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	request := domain.ModelRequest{Model: "m", UserPrompt: "繼續", History: []domain.Message{{Role: "user", Content: "查詢"}, {Role: "assistant", Content: "回答",
		Continuation: &domain.ModelContinuation{Protocol: codexContinuationProtocol, Scope: m.continuationScope, Model: "m", Items: []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"synthetic-state","summary":[]}`)}}}}}
	response, err := m.Stream(context.Background(), request, nil)
	if err != nil || len(bodies) != 2 || !strings.Contains(bodies[0], "synthetic-state") {
		t.Fatalf("未移除推理狀態後重送：%v，請求 %d 次", err, len(bodies))
	}
	if response.Usage.CacheReadTokens != 60 || response.Usage.CacheWriteTokens != 30 || response.Usage.InputTokens != 100 {
		t.Fatalf("快取用量不符：%+v", response.Usage)
	}
	if _, err := m.Stream(context.Background(), request, nil); err != nil || len(bodies) != 3 {
		t.Fatalf("已拒收的狀態不應再送出：%v，請求 %d 次", err, len(bodies))
	}
}

// 快取路由鍵只送給 OpenAI 官方端點，相容服務不會收到不認得的欄位。
func TestPromptCacheKeyOnlyForOfficialEndpoint(t *testing.T) {
	for base, want := range map[string]string{
		"https://api.openai.com/v1":              "ses_1",
		"https://API.OpenAI.com/v1":              "ses_1",
		"http://127.0.0.1:8080/v1":               "",
		"https://api.openai.com.example.test/v1": "",
		"https://example.test/api.openai.com/v1": "",
	} {
		m, err := New(Config{BaseURL: base, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if got := m.promptCacheKey(" ses_1 ", "m"); got != want {
			t.Errorf("%s 的快取路由鍵為 %q", base, got)
		}
	}
	body, err := bodyBytes(chatRequest{Model: "m", PromptCacheKey: "ses_1"}.encode(encodedItems[chatMessage]{}))
	if err != nil || !strings.Contains(string(body), `"prompt_cache_key":"ses_1"`) {
		t.Fatalf("請求未帶快取路由鍵：%s %v", body, err)
	}
	body, err = bodyBytes(chatRequest{Model: "m"}.encode(encodedItems[chatMessage]{}))
	if err != nil || strings.Contains(string(body), "prompt_cache_key") {
		t.Fatalf("空值不應送出：%s %v", body, err)
	}
	var usage usagePayload
	if err := json.Unmarshal([]byte(`{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":60,"cache_write_tokens":30}}`), &usage); err != nil {
		t.Fatal(err)
	}
	if got := usage.domainUsage(domain.Usage{}); got.CacheReadTokens != 60 || got.CacheWriteTokens != 30 || got.InputTokens != 100 {
		t.Fatalf("快取寫入量不符：%+v", got)
	}
}
