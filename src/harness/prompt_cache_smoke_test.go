package harness

import (
	"AgenticService/src/adapters/openaicompat"
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// 本檔用真正的協定轉接層量測「連續兩次請求共用多長的開頭」。提示快取比對的是
// 位元組完全相同的前綴，因此只看 Harness 組出的欄位不夠，必須檢查送上線的本文。

type promptCacheServer struct {
	mu       sync.Mutex
	protocol string
	toolCall func(request int) (name, arguments string)
	bodies   [][]byte
	http     *httptest.Server
	// deferTools 開啟 Claude 的延後載入；window 為 0 時採用 200,000。
	deferTools bool
	window     int
	// summary 是收到沿用快取的摘要請求時的回答；空字串代表照一般請求回答。
	summary string
	// reject 回傳非空字串時，以該訊息回覆 400。
	reject func(body string) string
}

func newPromptCacheServer(t testing.TB, protocol string, toolCall func(int) (string, string)) *promptCacheServer {
	t.Helper()
	server := &promptCacheServer{protocol: protocol, toolCall: toolCall}
	server.http = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		server.mu.Lock()
		server.bodies = append(server.bodies, body)
		index := len(server.bodies)
		server.mu.Unlock()
		if server.reject != nil {
			if message := server.reject(string(body)); message != "" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": message}})
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if server.summary != "" && isCachedSummaryBody(body) {
			server.respond(w, index, "", "", server.summary)
			return
		}
		name, arguments := server.toolCall(index)
		server.respond(w, index, name, arguments, fmt.Sprintf("完成第 %d 次回答", index))
	}))
	t.Cleanup(server.http.Close)
	return server
}

// isCachedSummaryBody 不受 JSON 是否跳脫角括號影響。
func isCachedSummaryBody(body []byte) bool {
	return strings.Contains(string(body), "Harness 必須先壓縮這段對話才能繼續")
}

func (s *promptCacheServer) respond(w io.Writer, index int, name, arguments, answer string) {
	send := func(format string, values ...any) { _, _ = fmt.Fprintf(w, "data: "+format+"\n\n", values...) }
	switch s.protocol {
	case "claude":
		send(`{"type":"message_start","message":{"id":"msg_%d","model":"synthetic","usage":{"input_tokens":10,"cache_read_input_tokens":90}}}`, index)
		send(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		send(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signature-%d"}}`, index)
		send(`{"type":"content_block_stop","index":0}`)
		if name == "" {
			send(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
			send(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}`, answer)
			send(`{"type":"content_block_stop","index":1}`)
			send(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`)
		} else {
			send(`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_%d","name":%q,"input":{}}}`, index, name)
			send(`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":%q}}`, arguments)
			send(`{"type":"content_block_stop","index":1}`)
			send(`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`)
		}
		send(`{"type":"message_stop"}`)
	case "responses":
		output := fmt.Sprintf(`{"type":"message","content":[{"type":"output_text","text":%q}]}`, answer)
		if name != "" {
			output = fmt.Sprintf(`{"type":"function_call","id":"fc_%d","call_id":"call_%d","name":%q,"arguments":%q}`, index, index, name, arguments)
		}
		send(`{"type":"response.completed","response":{"id":"resp_%d","model":"synthetic","output":[%s],"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":90},"output_tokens":5,"total_tokens":105}}}`, index, output)
	default:
		if name == "" {
			send(`{"model":"synthetic","choices":[{"index":0,"delta":{"content":%q}}]}`, answer)
			send(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
		} else {
			send(`{"model":"synthetic","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_%d","type":"function","function":{"name":%q,"arguments":%q}}]}}]}`, index, name, arguments)
			send(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		}
		send(`{"choices":[],"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":90},"completion_tokens":5,"total_tokens":105}}`)
		send(`[DONE]`)
	}
}

func (s *promptCacheServer) model(t testing.TB) *openaicompat.Model {
	t.Helper()
	window := s.window
	if window == 0 {
		window = 200_000
	}
	model, err := openaicompat.New(openaicompat.Config{
		UseClaude: s.protocol == "claude", UseResponses: s.protocol == "responses",
		BaseURL: s.http.URL + "/v1", Model: "synthetic", MaxAttempts: 1, StreamIncludeUsage: true,
		DeferToolLoading: s.deferTools, ContextWindow: window, Logger: logging.Discard(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return model
}

// promptSegments 依上游比對前綴的順序（工具 → 指示 → 訊息）攤平請求本文。
// marked 標出帶有快取斷點的片段；斷點本身不是內容，比對前先移除。
func promptSegments(t testing.TB, body []byte) (segments []string, marked []bool) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	deferred := deferredDefinitionsOnWire(t, payload)
	add := func(value any) {
		breakpoint := false
		if object, ok := value.(map[string]any); ok {
			if object["defer_loading"] == true {
				return // 只宣告的工具不在前綴內，被引用時才在引用處展開。
			}
			_, breakpoint = object["cache_control"]
			delete(object, "cache_control")
			if references, ok := object["content"].([]any); ok && object["type"] == "tool_result" {
				for index, reference := range references {
					references[index] = []any{reference, deferred[reference.(map[string]any)["tool_name"].(string)]}
				}
			}
		}
		encoded, _ := json.Marshal(value)
		segments, marked = append(segments, string(encoded)), append(marked, breakpoint)
	}
	for _, key := range []string{"tools", "instructions", "system", "input", "messages"} {
		switch values := payload[key].(type) {
		case string:
			add(values)
		case []any:
			for _, value := range values {
				message, ok := value.(map[string]any)
				blocks, nested := message["content"].([]any)
				if key != "messages" || !ok || !nested {
					add(value)
					continue
				}
				for _, block := range blocks {
					add(block)
					segments[len(segments)-1] = fmt.Sprint(message["role"]) + segments[len(segments)-1]
				}
			}
		}
	}
	return segments, marked
}

// deferredDefinitionsOnWire 收集只宣告的工具，並檢查官方文件列出會被 400 拒絕的情況。
func deferredDefinitionsOnWire(t testing.TB, payload map[string]any) map[string]any {
	t.Helper()
	deferred := map[string]any{}
	tools, _ := payload["tools"].([]any)
	for index, value := range tools {
		tool := value.(map[string]any)
		if tool["defer_loading"] != true {
			if len(deferred) > 0 {
				t.Fatalf("一般工具 %v 排在延後載入的工具之後（第 %d 個）", tool["name"], index)
			}
			continue
		}
		if _, marked := tool["cache_control"]; marked {
			t.Fatalf("延後載入的工具 %v 不可帶有快取斷點", tool["name"])
		}
		deferred[tool["name"].(string)] = tool
	}
	if len(tools) > 0 && len(deferred) == len(tools) {
		t.Fatal("不可將所有工具都延後載入")
	}
	messages, _ := payload["messages"].([]any)
	for _, message := range messages {
		blocks, _ := message.(map[string]any)["content"].([]any)
		for _, block := range blocks {
			references, _ := block.(map[string]any)["content"].([]any)
			for _, reference := range references {
				name, _ := reference.(map[string]any)["tool_name"].(string)
				if deferred[name] == nil {
					t.Fatalf("引用了未宣告的工具 %q", name)
				}
			}
		}
	}
	return deferred
}

func promptSize(segments []string) int {
	size := 0
	for _, segment := range segments {
		size += len(segment)
	}
	return size
}

// promptCacheRatios 回傳每次請求可由快取供應的比例。Claude 只在先前標過斷點的位置
// 才有快取，而且從斷點最多往回找 20 個區塊；其他協定由上游自動比對最長前綴。
func promptCacheRatios(t testing.TB, protocol string, bodies [][]byte) []float64 {
	t.Helper()
	written := map[string]bool{}
	var previous [][]string
	ratios := make([]float64, 0, len(bodies))
	for _, body := range bodies {
		segments, marked := promptSegments(t, body)
		hit := 0
		if protocol == "claude" {
			breakpoints := 0
			for index := range segments {
				if !marked[index] {
					continue
				}
				breakpoints++
				for position := index; position >= 0 && position > index-20; position-- {
					if written[strings.Join(segments[:position+1], "\x00")] {
						hit = max(hit, promptSize(segments[:position+1]))
						break
					}
				}
			}
			if breakpoints > 4 {
				t.Fatalf("快取斷點 %d 個，超過上游允許的 4 個", breakpoints)
			}
			for index := range segments {
				if marked[index] {
					written[strings.Join(segments[:index+1], "\x00")] = true
				}
			}
		} else {
			for _, earlier := range previous {
				shared := 0
				for shared < len(segments) && shared < len(earlier) && segments[shared] == earlier[shared] {
					shared++
				}
				hit = max(hit, promptSize(segments[:shared]))
			}
			previous = append(previous, segments)
		}
		ratios = append(ratios, float64(hit)/float64(promptSize(segments)))
	}
	return ratios
}

func promptCacheRunner(t testing.TB, server *promptCacheServer) (*Runner, domain.Session) {
	t.Helper()
	session := testSession()
	sessions := newMemorySessions(session)
	model := server.model(t)
	result := strings.Repeat("合成工具結果 synthetic result line\n", 40)
	return &Runner{
		Model:        model,
		Logger:       logging.Discard(),
		ToolCallMode: ToolCallModeNative,
		SystemPrompt: strings.Repeat("固定系統提示。", 60),
		Sessions:     sessions,
		Context:      &ContextManager{Model: model, Sessions: sessions, Logger: logging.Discard()},
		Tools: &fakeTools{
			definitions: []domain.ToolDefinition{
				{Name: "file_read", Description: "讀取檔案", ReadOnly: true, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}},
				{Name: "file_write", Description: "寫入檔案", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}},
			},
			execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
				return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: fmt.Sprintf("%v\n%s", call.Arguments["path"], result)}, nil
			},
		},
	}, session
}

func TestToolLoopReusesPromptPrefixSmoke(t *testing.T) {
	const turns = 8
	for _, protocol := range []string{"chat", "claude", "responses"} {
		for _, tool := range []string{"file_read", "file_write"} {
			t.Run(protocol+"/"+tool, func(t *testing.T) {
				server := newPromptCacheServer(t, protocol, func(request int) (string, string) {
					if request%(turns+1) == 0 {
						return "", ""
					}
					return tool, fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
				})
				runner, session := promptCacheRunner(t, server)
				for run := range 2 {
					result, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: fmt.Sprintf("第 %d 個問題", run+1)}, nil)
					if err != nil {
						t.Fatal(err)
					}
					// 測試伺服器每次回報 90 個命中的 token；Run 總數與分項都要保留。
					want := 90 * (turns + 1)
					if result.Usage == nil || result.Usage.CacheReadTokens != want || len(result.Usage.ByModel) != 1 || result.Usage.ByModel[0].CacheReadTokens != want {
						t.Fatalf("快取命中量沒有帶到 Run 用量：%+v", result.Usage)
					}
				}
				ratios := promptCacheRatios(t, protocol, server.bodies)
				t.Logf("各請求可命中比例：%.2f", ratios)
				if len(ratios) != 2*(turns+1) {
					t.Fatalf("請求數 %d", len(ratios))
				}
				for index, ratio := range ratios[1:] {
					if ratio < 0.8 {
						t.Errorf("第 %d 次請求只有 %.2f 可由快取供應", index+2, ratio)
					}
				}
				if protocol != "claude" {
					return
				}
				// 思考簽章綁定完整前綴。開頭不變時，每一輪的思考都應該原樣送回。
				for index, body := range server.bodies {
					if got := strings.Count(string(body), `"signature":"signature-`); got != index {
						t.Fatalf("第 %d 次請求保留 %d 個思考區塊，預期 %d", index+1, got, index)
					}
				}
			})
		}
	}
}

// 執行中的追問只追加在尾端，之後的請求仍須原樣保留它，不能回頭刪除。
func TestDirectiveKeepsPromptPrefixSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			server := newPromptCacheServer(t, protocol, func(request int) (string, string) {
				if request == 2 || request == 6 {
					return "", ""
				}
				return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
			})
			runner, session := promptCacheRunner(t, server)
			runner.MaxCompletionChecks = 1
			tools := runner.Tools.(*fakeTools)
			succeed := tools.execute
			tools.execute = func(ctx context.Context, session domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
				result, err := succeed(ctx, session, call)
				result.IsError = call.ID == "call_1"
				return result, err
			}
			if _, err := runner.Run(context.Background(), Input{RunID: "run", Session: session, UserInput: "讀取檔案"}, nil); err != nil {
				t.Fatal(err)
			}
			if len(server.bodies) < 5 || !strings.Contains(string(server.bodies[2]), "completion_check") {
				t.Fatalf("沒有觸發完成度追問：requests=%d", len(server.bodies))
			}
			previous, _ := promptSegments(t, server.bodies[0])
			for index, body := range server.bodies[1:] {
				segments, _ := promptSegments(t, body)
				if len(segments) <= len(previous) || strings.Join(segments[:len(previous)], "\x00") != strings.Join(previous, "\x00") {
					t.Fatalf("第 %d 次請求改寫了先前送出的內容", index+2)
				}
				previous = segments
			}
		})
	}
}
