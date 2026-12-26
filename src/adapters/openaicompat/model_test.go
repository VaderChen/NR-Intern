package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestStreamSendsRequiredNativeToolChoice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload chatRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		if payload.ToolChoice != "required" {
			t.Errorf("tool_choice = %q, want required", payload.ToolChoice)
		}
		if len(payload.Tools) != 1 || payload.Tools[0].Function.Name != "provider_connection_test" {
			t.Errorf("tools = %+v, want provider_connection_test", payload.Tools)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"model":"test-model","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_probe","type":"function","function":{"name":"provider_connection_test","arguments":"{\"token\":\"ping\"}"}}]},"finish_reason":"tool_calls"}]}`)
	}))
	defer server.Close()
	model, err := New(Config{BaseURL: server.URL + "/v1", Model: "test-model", DisableStreaming: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	response, err := model.Stream(context.Background(), domain.ModelRequest{
		ToolChoice: "required",
		Tools: []domain.ToolDefinition{{
			Name:        "provider_connection_test",
			Description: "tool-call probe",
			InputSchema: map[string]any{"type": "object"},
		}},
	}, nil)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Name != "provider_connection_test" {
		t.Fatalf("tool calls = %+v, want provider_connection_test", response.ToolCalls)
	}
}

const toolReasoningConflict = `{"error":{"code":"invalid_request_error","param":"reasoning_effort","message":"Function tools with reasoning_effort are not supported for test-model in /v1/chat/completions. To use function tools, use /v1/responses or set reasoning_effort to 'none'."}}`

func TestSmokeChatRecoversFromToolReasoningConflict(t *testing.T) {
	var requests []chatRequest
	var requestMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload chatRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requestMu.Lock()
		requests = append(requests, payload)
		requestMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case payload.Model == "test-model" && len(payload.Tools) > 0 && payload.ReasoningEffort != domain.ThinkingModeNone:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, toolReasoningConflict)
		case payload.MaxTokens > 0:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"code":"unsupported_parameter","param":"max_tokens","message":"Use 'max_completion_tokens' instead."}}`)
		case payload.ToolChoice == "required":
			_, _ = fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"id":"call_probe","type":"function","function":{"name":"provider_connection_test","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
		default:
			_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		}
	}))
	defer server.Close()
	model, err := New(Config{BaseURL: server.URL + "/v1", Model: "test-model", MaxOutputTokens: 1024, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	withTools := domain.ModelRequest{
		UserPrompt:   "測試工具呼叫",
		ThinkingMode: domain.ThinkingModeHigh,
		ToolChoice:   "required",
		Tools:        []domain.ToolDefinition{{Name: "provider_connection_test", InputSchema: map[string]any{"type": "object"}}},
	}
	var progress int
	for i := 0; i < 2; i++ {
		result, err := model.Stream(context.Background(), withTools, func(event domain.ModelEvent) error {
			if event.Type == domain.ModelEventProgress {
				progress++
			}
			return nil
		})
		if err != nil || len(result.ToolCalls) != 1 || result.ToolCalls[0].Name != "provider_connection_test" {
			t.Fatalf("工具呼叫 %+v，錯誤 %v", result.ToolCalls, err)
		}
	}
	if progress != 1 {
		t.Fatalf("相容性提示次數 = %d，預期 1", progress)
	}
	if _, err := model.Stream(context.Background(), domain.ModelRequest{UserPrompt: "純文字", ThinkingMode: domain.ThinkingModeHigh}, nil); err != nil {
		t.Fatal(err)
	}

	requestMu.Lock()
	defer requestMu.Unlock()
	wantEfforts := []string{"high", "none", "none", "none", "high"}
	if len(requests) != len(wantEfforts) {
		t.Fatalf("請求數量 = %d，預期 %d", len(requests), len(wantEfforts))
	}
	for i, payload := range requests {
		if payload.ReasoningEffort != wantEfforts[i] {
			t.Errorf("請求 %d 的 reasoning_effort = %q，預期 %q", i, payload.ReasoningEffort, wantEfforts[i])
		}
		if i < len(requests)-1 && (payload.ToolChoice != "required" || len(payload.Tools) != 1 || payload.Tools[0].Function.Name != "provider_connection_test") {
			t.Errorf("請求 %d 未保留工具與選用設定", i)
		}
		if i >= 2 && (payload.MaxCompletionTokens != 1024 || payload.MaxTokens != 0) {
			t.Errorf("請求 %d 未保留相容的輸出上限", i)
		}
	}
}

func TestChatToolReasoningFallbackRequiresMatchingRejection(t *testing.T) {
	for _, test := range []struct {
		name   string
		effort string
		body   string
	}{
		{"other_reasoning_error", "high", `{"error":{"code":"invalid_request_error","param":"reasoning_effort","message":"Invalid reasoning effort."}}`},
		{"already_none", "none", toolReasoningConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			model, err := New(Config{BaseURL: server.URL, Model: "test-model"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = model.Stream(context.Background(), domain.ModelRequest{
				ThinkingMode: test.effort,
				Tools:        []domain.ToolDefinition{{Name: "provider_connection_test"}},
			}, nil)
			if err == nil || requests.Load() != 1 {
				t.Fatalf("請求數量 = %d，錯誤 = %v", requests.Load(), err)
			}
		})
	}
}

// 上游連 none 也拒絕時只能改用文字工具協定；記住模型與思考程度，之後不必再送必定被拒絕的請求。
func TestRejectedNativeToolsAreRemembered(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload chatRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		if payload.ReasoningEffort == domain.ThinkingModeNone {
			_, _ = fmt.Fprint(w, `{"error":{"code":"unsupported_value","param":"reasoning_effort","message":"Unsupported value: 'reasoning_effort' does not support 'none' with this model."}}`)
			return
		}
		_, _ = fmt.Fprint(w, toolReasoningConflict)
	}))
	defer server.Close()
	model, err := New(Config{BaseURL: server.URL, Model: "test-model", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	remembered := func() string { return strings.Join(model.Capabilities("").TextToolThinking, ",") }
	if remembered() != "" {
		t.Fatalf("還沒有被拒絕就改用文字工具：%q", remembered())
	}
	request := domain.ModelRequest{UserPrompt: "測試", Tools: []domain.ToolDefinition{{Name: "file_read"}}}
	// 第一次由 none 被拒得知；第二次已知 none 無效，改由工具與思考的衝突得知。重複被拒只記一次。
	for _, step := range []struct{ thinking, want string }{{"high", "high"}, {"low", "high,low"}, {"high", "high,low"}} {
		request.ThinkingMode = step.thinking
		if _, err := model.Stream(context.Background(), request, nil); !errors.Is(err, domain.ErrNativeToolsUnavailable) {
			t.Fatalf("thinking=%s：錯誤 = %v", step.thinking, err)
		}
		if remembered() != step.want {
			t.Errorf("thinking=%s：記住的思考程度 = %q，應為 %q", step.thinking, remembered(), step.want)
		}
	}
	if other := model.Capabilities("other-model").TextToolThinking; len(other) != 0 {
		t.Errorf("其他模型也受影響：%v", other)
	}
}

func TestMessagesKeepSystemHostToolsPhaseContextHistoryAndUserSeparate(t *testing.T) {
	model := &Model{instructionRole: "system"}
	messages := model.messages(domain.ModelRequest{
		SystemPrompt:  "SYSTEM",
		HostPrompt:    "HOST",
		ToolPrompt:    "TOOLS",
		PhasePrompt:   "FINALIZATION",
		ContextPrompt: "CONTEXT",
		History: []domain.Message{
			{Role: "user", Content: "OLD USER"},
			{Role: "assistant", Content: "OLD ASSISTANT"},
		},
		UserPrompt: "CURRENT USER",
	}, nil)
	if len(messages) != 8 {
		t.Fatalf("messages = %+v", messages)
	}
	wantRoles := []string{"system", "system", "system", "system", "user", "user", "assistant", "user"}
	wantContent := []string{"SYSTEM", "HOST", "TOOLS", "FINALIZATION", "CONTEXT", "OLD USER", "OLD ASSISTANT", "CURRENT USER"}
	for index := range messages {
		if messages[index].Role != wantRoles[index] || messages[index].Content != wantContent[index] {
			t.Fatalf("message[%d] = %+v, want role=%s content=%s", index, messages[index], wantRoles[index], wantContent[index])
		}
	}
}

// TestStreamDoesNotRetryAfterObservableStructuredDelta 防止工具呼叫參數已送到
// 前端後又重試，否則會產生兩份真正的產出。
//
// thinking 不在此列：它曾經也算，但一次長推理因為上游暫時性錯誤就整個作廢的
// 代價太大，而重試前送出的 agent.progress 已經在 event log 留下分界。
func TestStreamDoesNotRetryAfterObservableStructuredDelta(t *testing.T) {
	tests := []struct {
		name  string
		chunk string
		type_ string
	}{
		{
			name:  "tool call",
			chunk: `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"file_read","arguments":"{\\\"path\\\":"}}]}}]}`,
			type_: domain.ModelEventToolCallDelta,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				writer.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(writer, "data: %s\n\n", test.chunk)
				// 刻意不送 finish_reason / [DONE]，模擬串流在可見輸出後斷線。
			}))
			defer server.Close()
			model, err := New(Config{BaseURL: server.URL + "/v1", Model: "test-model", MaxAttempts: 2})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			sawOutput := false
			_, err = model.Stream(context.Background(), domain.ModelRequest{}, func(event domain.ModelEvent) error {
				if event.Type == test.type_ {
					sawOutput = true
				}
				return nil
			})
			if err == nil {
				t.Fatal("incomplete stream should fail")
			}
			if !sawOutput {
				t.Fatalf("did not receive %s before disconnect", test.type_)
			}
			if got := attempts.Load(); got != 1 {
				t.Fatalf("provider attempts = %d, want 1 after observable output", got)
			}
		})
	}
}
