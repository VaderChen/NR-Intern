package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// boundaryHistory 每次工作有要求、呼叫、結果與回答；boundaries 列出帶有 CacheBoundary 的要求。
func boundaryHistory(runs int, boundaries ...int) []domain.Message {
	var history []domain.Message
	for index := range runs {
		id := fmt.Sprintf("call_%d", index)
		history = append(history,
			domain.Message{Role: "user", Content: fmt.Sprintf("要求%d", index), CacheBoundary: slices.Contains(boundaries, index)},
			domain.Message{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: id, Name: "file_read", Arguments: map[string]any{"path": "a"}}}},
			domain.Message{Role: "tool", ToolCallID: id, ToolName: "file_read", Content: fmt.Sprintf("結果%d", index)},
			domain.Message{Role: "assistant", Content: fmt.Sprintf("回答%d", index)})
	}
	return append(history, domain.Message{Role: "user", Content: "最後的要求"})
}

// markedTexts 回傳帶有 field 標記的內容，工具定義以名稱表示。
func markedTexts(t *testing.T, body, field string) []string {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatal(err)
	}
	found := []string{}
	var visit func(any)
	visit = func(value any) {
		switch typed := value.(type) {
		case []any:
			for _, item := range typed {
				visit(item)
			}
		case map[string]any:
			if typed[field] != nil {
				text, _ := typed["text"].(string)
				if name, ok := typed["name"].(string); ok {
					text = name
				}
				found = append(found, text)
			}
			for _, key := range []string{"tools", "system", "messages", "input", "content"} {
				visit(typed[key])
			}
		}
	}
	visit(value)
	return found
}

func historyPointServer(t *testing.T, bodies *[]string, protocol string, reject func(string) string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		data, _ := io.ReadAll(r.Body)
		*bodies = append(*bodies, string(data))
		if param := reject(string(data)); param != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "Invalid type.", "param": param}})
			return
		}
		switch protocol {
		case "claude":
			_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"好"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
		case "responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"好\"}]}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n")
		default:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"好"},"finish_reason":"stop"}]}`)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// 移出舊工具結果後，前一個位置以前的內容不變；供應商只讀得到標過快取點的位置，因此兩個位置都要標示。
func TestHistoryCachePoints(t *testing.T) {
	accept := func(string) string { return "" }
	for _, protocol := range []string{"chat", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			var bodies []string
			server := historyPointServer(t, &bodies, protocol, accept)
			m, err := New(Config{BaseURL: server.URL + "/v1", UseResponses: protocol == "responses", DisableStreaming: protocol == "chat", APIKey: "synthetic", Model: "gpt-6.2-sol", MaxAttempts: 1})
			if err != nil {
				t.Fatal(err)
			}
			send := func(boundaries ...int) string {
				t.Helper()
				if _, err := m.Stream(context.Background(), domain.ModelRequest{SessionID: "s", SystemPrompt: "系統", Tools: trickyTools(), History: boundaryHistory(6, boundaries...)}, nil); err != nil {
					t.Fatal(err)
				}
				return bodies[len(bodies)-1]
			}
			plain := send(1, 2)
			if strings.Contains(plain, cacheBreakpointField) || plain != send() {
				t.Fatal("相容服務不應收到快取點，內容也不應因此改變")
			}
			m.officialOpenAI = true
			for _, step := range []struct {
				boundaries []int
				want       []string
			}{{nil, []string{"系統"}}, {[]int{1}, []string{"系統", "要求1"}}, {[]int{1, 3}, []string{"系統", "要求1", "要求3"}}, {[]int{1, 3, 4}, []string{"系統", "要求3", "要求4"}}} {
				if got := markedTexts(t, send(step.boundaries...), cacheBreakpointField); !slices.Equal(got, step.want) {
					t.Errorf("位置 %v 標示了 %v，應為 %v", step.boundaries, got, step.want)
				}
			}
			// 位置不再標示時，除了標示本身以外的內容都不可改變。
			marker := `,"prompt_cache_breakpoint":{"mode":"explicit"}`
			if two, three := send(1, 3), send(1, 3, 4); protocol == "chat" {
				head := func(body string) string {
					before, _, _ := strings.Cut(strings.ReplaceAll(body, marker, ""), "要求4")
					return strings.TrimSuffix(strings.TrimSuffix(before, `[{"type":"text","text":"`), `"`)
				}
				if head(two) != head(three) {
					t.Errorf("較早的內容改變：\n%s\n%s", head(two), head(three))
				}
			} else if strings.ReplaceAll(two, marker, "") != strings.ReplaceAll(three, marker, "") {
				t.Error("較早的內容改變")
			}
		})
	}
}

// 上游拒收歷史中的快取點時，與固定指示的快取點一樣移除後重送。
func TestRejectedHistoryCachePointIsRemoved(t *testing.T) {
	for protocol, param := range map[string]string{"chat": "messages[5].content[0]", "responses": "input[5].content[0]"} {
		var bodies []string
		server := historyPointServer(t, &bodies, protocol, func(body string) string {
			if strings.Contains(body, cacheBreakpointField) {
				return param
			}
			return ""
		})
		m, err := New(Config{BaseURL: server.URL + "/v1", UseResponses: protocol == "responses", DisableStreaming: protocol == "chat", APIKey: "synthetic", Model: "gpt-6.2-sol", MaxAttempts: 1})
		if err != nil {
			t.Fatal(err)
		}
		m.officialOpenAI = true
		if _, err := m.Stream(context.Background(), domain.ModelRequest{SessionID: "s", SystemPrompt: "系統", History: boundaryHistory(3, 1)}, nil); err != nil || len(bodies) != 2 {
			t.Errorf("%s：應移除標示後重送一次，共送出 %d 次：%v", protocol, len(bodies), err)
		}
	}
}

func TestClaudeHistoryBreakpoints(t *testing.T) {
	var bodies []string
	server := historyPointServer(t, &bodies, "claude", func(string) string { return "" })
	m, err := New(Config{BaseURL: server.URL + "/v1", UseClaude: true, DisableStreaming: true, APIKey: "synthetic", Model: "claude-test", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	tools := []domain.ToolDefinition{{Name: "file_read", InputSchema: map[string]any{"type": "object"}}}
	for name, step := range map[string]struct {
		tools      []domain.ToolDefinition
		boundaries []int
		rewritten  bool
		want       []string
	}{
		"沒有移出過":  {tools, nil, false, []string{"file_read", "系統", "回答5", "最後的要求"}},
		"第一次移出":  {tools, []int{1}, true, []string{"file_read", "要求1", "回答5", "最後的要求"}},
		"之後的請求":  {tools, []int{1, 3}, false, []string{"file_read", "要求3", "回答5", "最後的要求"}},
		"再次移出":   {tools, []int{1, 3, 4}, true, []string{"file_read", "要求3", "要求4", "最後的要求"}},
		"沒有工具定義": {nil, []int{1, 3}, true, []string{"系統", "要求1", "要求3", "最後的要求"}},
	} {
		request := domain.ModelRequest{SessionID: "s", SystemPrompt: "系統", Tools: step.tools, History: boundaryHistory(6, step.boundaries...), HistoryRewritten: step.rewritten}
		if _, err := m.Stream(context.Background(), request, nil); err != nil {
			t.Fatal(err)
		}
		if got := markedTexts(t, bodies[len(bodies)-1], "cache_control"); !reflect.DeepEqual(got, step.want) {
			t.Errorf("%s：標示了 %v，應為 %v", name, got, step.want)
		}
	}
}
