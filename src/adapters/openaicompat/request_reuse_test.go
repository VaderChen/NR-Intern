package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 每一步都由同一個 Model 沿用前一步的編碼，並與每次從頭編碼的 Model 比對，兩者必須逐位元組相同。
func TestReusedEncodingMatchesFreshRequests(t *testing.T) {
	replies := map[string]string{
		"chat":      `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"tool","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		"claude":    `{"type":"message","content":[{"type":"tool_use","id":"c","name":"tool","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`,
		"responses": "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"tool\",\"arguments\":\"{}\"}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n",
	}
	for protocol, reply := range replies {
		t.Run(protocol, func(t *testing.T) {
			var bodies []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || int64(len(body)) != r.ContentLength {
					t.Errorf("本文 %d bytes，Content-Length %d：%v", len(body), r.ContentLength, err)
				}
				bodies = append(bodies, string(body))
				if protocol == "responses" {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = io.WriteString(w, reply)
			}))
			defer server.Close()
			open := func() *Model {
				m, err := New(Config{UseClaude: protocol == "claude", UseResponses: protocol == "responses", BaseURL: server.URL + "/v1", APIKey: "synthetic", Model: "m"})
				if err != nil {
					t.Fatal(err)
				}
				return m
			}
			kept := func(m *Model) int {
				return len(m.chatItems.sessions) + len(m.claudeItems.sessions) + len(m.codexItems.sessions)
			}
			reusing := open()
			send := func(name string, request domain.ModelRequest) {
				t.Helper()
				bodies = nil
				request.SessionID, request.SystemPrompt, request.Tools = "s", "系統", trickyTools()
				for _, m := range []*Model{reusing, open()} {
					if result, err := m.Stream(context.Background(), request, nil); err != nil || len(result.ToolCalls) != 1 {
						t.Fatalf("%s：%v %+v", name, err, result)
					}
				}
				if len(bodies) != 2 || bodies[0] != bodies[1] {
					t.Fatalf("%s：沿用編碼後的本文不同\n%.400s\n%.400s", name, bodies[0], bodies[1])
				}
				if !json.Valid([]byte(bodies[0])) {
					t.Fatalf("%s：本文不是合法 JSON", name)
				}
			}
			history := trickyHistory()
			for end := 1; end <= len(history); end++ {
				send(fmt.Sprintf("第 %d 步", end), domain.ModelRequest{History: history[:end], UserPrompt: "工作"})
			}
			if kept(reusing) != 1 {
				t.Fatalf("保留了 %d 份編碼", kept(reusing))
			}
			// 歷史被改寫、縮短或整段換掉時，只有相同的部分可以沿用。
			edited := append([]domain.Message(nil), history...)
			edited[2].Content = "已移除的舊工具結果"
			edited[1].ToolCalls = []domain.ToolCall{{ID: edited[1].ToolCalls[0].ID, Name: "tool", Arguments: map[string]any{"messages": "改過"}}}
			send("改寫", domain.ModelRequest{History: edited, UserPrompt: "工作"})
			send("縮短", domain.ModelRequest{History: edited[4:], UserPrompt: "另一個工作"})
			send("換階段", domain.ModelRequest{History: edited, PhasePrompt: "收尾", ContextPrompt: "摘要"})

			reply = strings.NewReplacer(`"tool_calls":[{"id":"c","type":"function","function":{"name":"tool","arguments":"{}"}}]`, `"content":"完成"`, `"finish_reason":"tool_calls"`, `"finish_reason":"stop"`,
				`{"type":"tool_use","id":"c","name":"tool","input":{}}`, `{"type":"text","text":"完成"}`, `"stop_reason":"tool_use"`, `"stop_reason":"end_turn"`,
				`{"type":"function_call","call_id":"c","name":"tool","arguments":"{}"}`, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"完成"}]}`).Replace(reply)
			if _, err := reusing.Stream(context.Background(), domain.ModelRequest{SessionID: "s", History: history, UserPrompt: "工作"}, nil); err != nil {
				t.Fatal(err)
			}
			if kept(reusing) != 0 {
				t.Fatal("最後的回答之後仍保留編碼")
			}
		})
	}
}

func TestItemCacheIsBounded(t *testing.T) {
	var cache itemCache[chatMessage]
	value := encodedItems[chatMessage]{items: make([]chatMessage, 1), encoded: [][]byte{[]byte("{}")}}
	for index := range encodedItemsSessions + 5 {
		cache.keep(fmt.Sprint(index), value)
	}
	cache.keep("", value)
	cache.keep("0", value)
	if len(cache.sessions) != encodedItemsSessions {
		t.Fatalf("保留 %d 段對話", len(cache.sessions))
	}
	if len(cache.take("0").items) != 1 || len(cache.take("0").items) != 0 {
		t.Fatal("取出後應移除")
	}
}
