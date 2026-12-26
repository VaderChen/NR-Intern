package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSmokeContextLimitClassification(t *testing.T) {
	for _, tc := range []struct {
		message      string
		status, want int
	}{
		{"request (8982 tokens) exceeds the available context size (8192 tokens), try increasing it", 400, 8192},
		{"This model's maximum context length is 32768 tokens.", 400, 32768},
		{"prompt is too long: 9999 tokens > 8192 maximum", 400, 8192},
		{"request exceeds the available context size (8192 tokens)", 200, 0},
		{"maximum context length is 8192 tokens", 429, 0},
		{"invalid api key", 400, 0},
		{"maximum context length is 9999999999999999999999 tokens", 400, 0},
	} {
		e := &ProviderError{StatusCode: tc.status, Message: tc.message}
		if got := e.ContextWindowLimit(); got != tc.want {
			t.Fatalf("%q: %d != %d", tc.message, got, tc.want)
		}
	}
	m := &Model{contextWindow: 262144, defaultModel: "small"}
	m.observeContextLimit("small", 8192)
	m.replaceReportedModelLimits(map[string]ModelLimits{"small": {ContextWindow: 262144}})
	if m.Capabilities("small").ContextWindow != 8192 || m.Capabilities("other").ContextWindow != 262144 {
		t.Fatal("實測限制未依模型隔離或被目錄蓋掉")
	}
}

func TestSmokeHTTPContextLimitIsRememberedWithoutBlindRetry(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"request (8982 tokens) exceeds the available context size (8192 tokens), try increasing it"}}`))
	}))
	defer server.Close()
	model, err := New(Config{BaseURL: server.URL + "/v1", Model: "small", DisableStreaming: true, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	_, err = model.Stream(context.Background(), domain.ModelRequest{UserPrompt: "建立 HTML"}, nil)
	if err == nil || calls != 1 || model.Capabilities("small").ContextWindow != 8192 {
		t.Fatalf("err=%v calls=%d capabilities=%+v", err, calls, model.Capabilities("small"))
	}
}

func TestRequestRejectedExcludesUnrelatedFailures(t *testing.T) {
	for _, tc := range []struct {
		err  *ProviderError
		want bool
	}{
		{&ProviderError{StatusCode: 400}, true}, {&ProviderError{StatusCode: 413}, true}, {&ProviderError{StatusCode: 422}, true},
		{&ProviderError{Code: "400"}, true}, {&ProviderError{Code: "context_length_exceeded"}, false},
		{&ProviderError{StatusCode: 401}, false}, {&ProviderError{StatusCode: 404}, false}, {&ProviderError{StatusCode: 429}, false},
		{&ProviderError{StatusCode: 503, Code: "400"}, false}, {nil, false},
	} {
		if got := tc.err.RequestRejected(); got != tc.want {
			t.Errorf("%+v：%v", tc.err, got)
		}
	}
}
