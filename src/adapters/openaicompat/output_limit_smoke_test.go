package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
)

func TestSmokeChatSendsConfiguredOutputLimit(t *testing.T) {
	for _, limit := range []int{0, 1024} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				value, exists := payload["max_tokens"]
				if limit == 0 && exists || limit > 0 && value != float64(limit) {
					t.Errorf("max_tokens=%v exists=%v", value, exists)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
			}))
			defer server.Close()
			m, err := New(Config{BaseURL: server.URL + "/v1", Model: "small", DisableStreaming: true, MaxOutputTokens: limit})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.Stream(context.Background(), domain.ModelRequest{UserPrompt: "hi"}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSmokeChatNegotiatesOutputLimitPerModel(t *testing.T) {
	var fields []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		field := "max_tokens"
		if _, ok := payload["max_completion_tokens"]; ok {
			field = "max_completion_tokens"
			if _, both := payload["max_tokens"]; both {
				t.Error("同時送出兩個輸出上限")
			}
		}
		if payload[field] != float64(1024) {
			t.Errorf("輸出上限 %v", payload[field])
		}
		fields = append(fields, field)
		w.Header().Set("Content-Type", "application/json")
		if payload["model"] == "modern" && field == "max_tokens" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"unsupported_parameter","param":"max_tokens","message":"Use 'max_completion_tokens' instead."}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	m, err := New(Config{BaseURL: server.URL, Model: "modern", MaxOutputTokens: 1024, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"modern", "modern", "legacy"} {
		result, err := m.Stream(context.Background(), domain.ModelRequest{Model: model, UserPrompt: "hi"}, nil)
		if err != nil || result.Content != "ok" {
			t.Fatalf("模型 %s 回覆 %q，錯誤 %v", model, result.Content, err)
		}
	}
	if !slices.Equal(fields, []string{"max_tokens", "max_completion_tokens", "max_completion_tokens", "max_tokens"}) {
		t.Fatalf("實際欄位 %v", fields)
	}
}
