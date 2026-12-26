package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 每一步的歷史都從對話紀錄讀回，送出的呼叫必須與模型當初的回應相同：數字不失真，
// 沒有參數時仍是空物件。
func TestStoredHistoryEncodesLikeTheLiveOne(t *testing.T) {
	calls, err := decodeToolCalls([]toolCall{
		{ID: "call-1", Function: functionCall{Name: "tool", Arguments: `{"id":1234567890123456789,"price":1.10,"ratio":5.0,"big":1e3,"items":[{"id":9007199254740993}],"text":"<a> & \u2028"}`}},
		{ID: "call-2", Function: functionCall{Name: "tool", Arguments: `{}`}},
		{ID: "call-3", Function: functionCall{Name: "tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	live := []domain.Message{
		{ID: "u", Role: "user", Content: "查詢"},
		{ID: "a", Role: "assistant", Content: "處理中", ToolCalls: calls},
		{ID: "t1", Role: "tool", ToolCallID: "call-1", ToolName: "tool", Content: "一"},
		{ID: "t2", Role: "tool", ToolCallID: "call-2", ToolName: "tool", Content: "二"},
		{ID: "t3", Role: "tool", ToolCallID: "call-3", ToolName: "tool", Content: "三"},
	}
	encoded, err := json.Marshal(live)
	if err != nil {
		t.Fatal(err)
	}
	var stored []domain.Message
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	for _, config := range []Config{{}, {UseClaude: true}, {UseResponses: true}} {
		var bodies []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(body))
			w.WriteHeader(http.StatusBadRequest)
		}))
		config.BaseURL, config.APIKey, config.Model = server.URL+"/v1", "synthetic", "m"
		for _, history := range [][]domain.Message{live, stored} {
			m, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = m.Stream(context.Background(), domain.ModelRequest{SessionID: "s", SystemPrompt: "系統", Tools: trickyTools(), History: history, UserPrompt: "繼續"}, nil)
		}
		server.Close()
		if len(bodies) != 2 || bodies[0] != bodies[1] {
			t.Fatalf("claude=%v responses=%v：讀回後的請求不同\n%s", config.UseClaude, config.UseResponses, bodies)
		}
	}
}
