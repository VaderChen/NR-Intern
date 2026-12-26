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

type effortRequest struct {
	OutputConfig *claudeOutputConfig `json:"output_config"`
	Messages     []struct {
		Role         string              `json:"role"`
		Content      []map[string]any    `json:"content"`
		OutputConfig *claudeOutputConfig `json:"output_config"`
	} `json:"messages"`
	beta string
}

// 中途改變思考程度時，請求層級維持原值，切換位置放一則只含程度的 system 訊息；
// 非官方端點或拒收過的模型改用請求層級的設定。
func TestClaudeEffortChangeKeepsTheRequestLevel(t *testing.T) {
	history := []domain.Message{
		{Role: "user", Content: "第一題", Metadata: map[string]any{"thinking_mode": "medium"}},
		{Role: "assistant", Content: "第一題的回答"},
		{Role: "user", Content: "註記", Metadata: map[string]any{"phase": domain.MessagePhaseHarnessNote, domain.MessageThinkingMode: "high"}},
	}
	request := domain.ModelRequest{SessionID: "s", SystemPrompt: "指示", History: history, ThinkingMode: "high", BaseThinkingMode: "medium"}
	for _, test := range []struct {
		name             string
		official, reject bool
		requests         int
	}{{"official", true, false, 2}, {"compatible", false, false, 2}, {"rejected", true, true, 3}} {
		t.Run(test.name, func(t *testing.T) {
			var received []effortRequest
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				value := effortRequest{beta: r.Header.Get("anthropic-beta")}
				if err := json.NewDecoder(r.Body).Decode(&value); err != nil {
					t.Error(err)
				}
				received = append(received, value)
				w.Header().Set("Content-Type", "application/json")
				if test.reject && strings.Contains(value.beta, claudeEffortBeta) {
					w.WriteHeader(http.StatusBadRequest)
					io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"output_config.effort requires a model that supports per-turn effort; this model does not"}}`)
					return
				}
				io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn"}`)
			}))
			defer server.Close()
			m, err := New(Config{UseClaude: true, BaseURL: server.URL, Model: "synthetic", DisableStreaming: true, MaxAttempts: 1, ExtraHeaders: map[string]string{"anthropic-beta": "custom"}})
			if err != nil {
				t.Fatal(err)
			}
			m.officialClaude = test.official
			for range 2 {
				if _, err := m.Stream(context.Background(), request, nil); err != nil {
					t.Fatal(err)
				}
			}
			if len(received) != test.requests {
				t.Fatalf("送出 %d 次請求，預期 %d", len(received), test.requests)
			}
			marked := test.official && !test.reject
			if m.Capabilities("").ThinkingChanges != marked {
				t.Error("能力回報與實際行為不同")
			}
			last := received[len(received)-1]
			tail := last.Messages[len(last.Messages)-1]
			if !marked {
				if last.OutputConfig.Effort != "high" || tail.Role != "user" || last.beta != "custom" {
					t.Errorf("應改用請求層級的設定：%+v", last)
				}
				return
			}
			if last.OutputConfig.Effort != "medium" || last.beta != "custom,"+claudeEffortBeta {
				t.Errorf("請求層級的程度或 beta 功能不符：%+v", last)
			}
			// Run 自己的 thinking_mode 不是切換點。
			if len(last.Messages) != 4 || tail.Role != "system" || tail.Content == nil || len(tail.Content) != 0 || tail.OutputConfig == nil || tail.OutputConfig.Effort != "high" {
				t.Errorf("切換訊息不符：%+v", last.Messages)
			}
			// 切換訊息沒有內容可標記，快取斷點落在前一則。
			if last.Messages[2].Content[0]["cache_control"] == nil {
				t.Error("最後一則有內容的訊息沒有快取斷點")
			}
		})
	}
}

func TestClaudeEffortChangeOnlyOnOfficialEndpoint(t *testing.T) {
	for endpoint, want := range map[string]bool{"https://api.anthropic.com/v1": true, "https://proxy.example/v1": false, "https://api.anthropic.com.example/v1": false} {
		m, err := New(Config{UseClaude: true, BaseURL: endpoint, Model: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		if m.Capabilities("").ThinkingChanges != want {
			t.Errorf("%s 的判斷應為 %v", endpoint, want)
		}
	}
}
