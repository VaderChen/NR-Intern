package openaicompat

import (
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type threadBody struct {
	Model      string            `json:"model"`
	System     json.RawMessage   `json:"system"`
	Tools      json.RawMessage   `json:"tools"`
	ToolChoice json.RawMessage   `json:"tool_choice"`
	Output     json.RawMessage   `json:"output_config"`
	Messages   []json.RawMessage `json:"messages"`
	Thread     *struct {
		Type     string `json:"type"`
		Previous string `json:"previous_message_id"`
	} `json:"thread"`
	beta string
}

// threadServer 依官方文件的規則保存對話：只能從最後一則回覆接續，固定欄位不可改變，不可重送已保存的內容。
type threadServer struct {
	t *testing.T
	*httptest.Server
	stored   map[string]threadBody // 回覆 ID → 包含那則回覆的整段對話。
	sizes    []int64
	kinds    []string
	betas    []string
	replies  []string // 依序使用的回覆內容；用完後重複最後一則。
	reject   func(threadBody) (int, string)
	message  string
	stop     string
	received []threadBody // 每次請求實際代表的整段對話。
}

const threadReply = `[{"type":"thinking","thinking":"想","signature":"sig-%[1]d"},{"type":"tool_use","id":"toolu_%[1]d","name":"lookup","input":{"zebra":%[1]d,"alpha":"<甲>"}}]`

func newThreadServer(t *testing.T) *threadServer {
	s := &threadServer{t: t, stored: map[string]threadBody{}, replies: []string{threadReply}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *threadServer) fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q,"details":{"error_code":%q}}}`, message, code)
}

func (s *threadServer) serve(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	var body threadBody
	if err := json.Unmarshal(data, &body); err != nil {
		s.t.Error(err)
	}
	kind, beta := "whole", r.Header.Get("anthropic-beta")
	if body.Thread != nil {
		kind = body.Thread.Type
		if !strings.Contains(beta, claudeThreadsBeta) {
			s.t.Error("使用執行緒卻沒有 beta 標頭")
		}
	}
	s.kinds, s.sizes, s.betas = append(s.kinds, kind), append(s.sizes, int64(len(data))), append(s.betas, beta)
	if s.reject != nil {
		if status, code := s.reject(body); status != 0 {
			s.fail(w, status, code, firstText(s.message, "rejected"))
			return
		}
	}
	body.beta = beta
	whole, marks := body, bytes.Count(data, []byte(`"cache_control"`))
	last := len(body.Messages) - 1
	if last > 0 && bytes.Contains(body.Messages[last], []byte(`"content":[]`)) {
		last-- // 只改變思考程度的訊息沒有區塊。
	}
	if last >= 0 && !bytes.HasSuffix(body.Messages[last], []byte(`"cache_control":{"type":"ephemeral"}}]}`)) {
		s.t.Errorf("最後一個區塊沒有快取斷點：%s", body.Messages[last])
	}
	if kind == "continue" {
		previous, found := s.stored[body.Thread.Previous]
		if !found {
			s.fail(w, http.StatusNotFound, "thread_not_found", "no such thread")
			return
		}
		if body.System != nil || body.Tools != nil || len(body.Messages) == 0 {
			s.t.Errorf("接續時不可送出開頭或空的訊息：%s", data)
		}
		var first struct{ Role string }
		if json.Unmarshal(body.Messages[0], &first); first.Role != "user" {
			s.t.Errorf("接續內容應從使用者訊息開始：%s", body.Messages[0])
		}
		if body.Model != previous.Model || !bytes.Equal(body.ToolChoice, previous.ToolChoice) || !bytes.Equal(body.Output, previous.Output) || beta != previous.beta {
			s.fail(w, http.StatusBadRequest, "thread_fingerprint_mismatch", "fixed fields differ")
			s.t.Error("固定欄位改變時應重新建立執行緒")
			return
		}
		delete(s.stored, body.Thread.Previous)
		whole.System, whole.Tools = previous.System, previous.Tools
		whole.Messages = append(slices.Clone(previous.Messages), body.Messages...)
		marks += bytes.Count(previous.System, []byte(`"cache_control"`)) + bytes.Count(previous.Tools, []byte(`"cache_control"`))
	}
	if marks > claudeMaxBreakpoints {
		s.t.Errorf("斷點過多：%d", marks)
	}
	s.received = append(s.received, whole)
	index := len(s.received)
	reply := fmt.Sprintf(s.replies[min(index, len(s.replies))-1], index)
	reply, _, _ = strings.Cut(reply, "%!(EXTRA")
	stop := firstText(s.stop, "tool_use")
	id := fmt.Sprintf("msg_%d", index)
	if kind != "whole" {
		whole.Messages = append(slices.Clone(whole.Messages), json.RawMessage(`{"role":"assistant","content":`+reply+`}`))
		s.stored[id] = whole
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"type":"message","id":%q,"content":%s,"stop_reason":%q,"usage":{"input_tokens":1,"output_tokens":1}}`, id, reply, stop)
}

func threadModel(t *testing.T, url string, enabled bool) *Model {
	m, err := New(Config{UseClaude: true, BaseURL: url, Model: "synthetic", APIKey: "synthetic", DisableStreaming: true, MaxAttempts: 1, ContinuationKey: []byte("key")})
	if err != nil {
		t.Fatal(err)
	}
	m.officialClaude, m.threads.enabled = true, enabled
	return m
}

func threadRequest() domain.ModelRequest {
	return domain.ModelRequest{SessionID: "s", SystemPrompt: strings.Repeat("指示", 200), ThinkingMode: "medium", BaseThinkingMode: "medium",
		Tools:   []domain.ToolDefinition{{Name: "lookup", Description: strings.Repeat("查詢", 200), InputSchema: map[string]any{"type": "object"}}},
		History: []domain.Message{{Role: "user", Content: "開始"}}}
}

// step 送出一次請求，並像 Harness 一樣把回覆與工具結果接到歷史。
func threadStep(t *testing.T, m *Model, request *domain.ModelRequest) domain.ModelResponse {
	t.Helper()
	response, err := m.Stream(context.Background(), *request, nil)
	if err != nil {
		t.Fatal(err)
	}
	history := append(slices.Clone(request.History), domain.Message{Role: "assistant", Content: strings.TrimSpace(response.Content), ToolCalls: response.ToolCalls, Continuation: response.Continuation.Clone()})
	for _, call := range response.ToolCalls {
		history = append(history, domain.Message{Role: "tool", ToolCallID: call.ID, Content: strings.Repeat("結果", 300)})
	}
	request.History = append(history, domain.Message{Role: "user", Content: fmt.Sprintf("註記 %d", len(history)), Metadata: map[string]any{"phase": domain.MessagePhaseHarnessNote}})
	return response
}

// plainMessages 移除斷點，留下模型看到的內容；參數欄位的次序保持原樣。
func plainMessages(messages []json.RawMessage) string {
	var output strings.Builder
	for _, message := range messages {
		output.Write(bytes.ReplaceAll(bytes.ReplaceAll(message, claudeBreakpointField, nil), []byte(`\u003c甲\u003e`), []byte("<甲>")))
		output.WriteByte('\n')
	}
	return output.String()
}

func TestClaudeThreadSendsOnlyNewMessages(t *testing.T) {
	server := newThreadServer(t)
	server.replies = []string{
		threadReply,
		`[{"type":"thinking","thinking":"一","signature":"s"},{"type":"text","text":" 進度 "},{"type":"thinking","thinking":"二","signature":"s"},{"type":"tool_use","id":"toolu_%[1]d","name":"lookup","input":{"b":1,"a":2}}]`,
		`[{"type":"tool_use","id":"toolu_%[1]d","name":"lookup","input":{"a":1}},{"type":"tool_use","id":"toolu_%[1]d_b","name":"lookup","input":{}}]`,
		threadReply,
	}
	m, request := threadModel(t, server.URL, true), threadRequest()
	for range 6 {
		threadStep(t, m, &request)
	}
	if want := []string{"create", "continue", "continue", "continue", "continue", "continue"}; !slices.Equal(server.kinds, want) {
		t.Fatalf("請求種類 %v", server.kinds)
	}
	if server.sizes[5] > server.sizes[0] || server.sizes[5] > 3000 {
		t.Errorf("接續的請求沒有變小：%v", server.sizes)
	}
	// 重新啟動後從對話紀錄讀回，必須送出與執行緒中逐字相同的對話，思考與快取才都仍然有效。
	data, err := json.Marshal(request.History)
	if err != nil {
		t.Fatal(err)
	}
	restarted := request
	restarted.History = nil
	if err := json.Unmarshal(data, &restarted.History); err != nil {
		t.Fatal(err)
	}
	thread := threadModel(t, server.URL, true)
	threadStep(t, m, &request)
	threadStep(t, thread, &restarted)
	continued, replayed := server.received[6], server.received[7]
	if server.kinds[6] != "continue" || server.kinds[7] != "create" {
		t.Fatalf("請求種類 %v", server.kinds)
	}
	normalize := func(body threadBody) string {
		var messages []json.RawMessage
		for _, message := range body.Messages {
			var value struct {
				Role    string            `json:"role"`
				Content []json.RawMessage `json:"content"`
			}
			if err := json.Unmarshal(message, &value); err != nil {
				t.Fatal(err)
			}
			for index, block := range value.Content {
				var parsed claudeBlock
				if err := json.Unmarshal(block, &parsed); err != nil {
					t.Fatal(err)
				}
				parsed.CacheControl = nil
				value.Content[index], _ = json.Marshal(parsed)
			}
			encoded, _ := json.Marshal(value)
			messages = append(messages, encoded)
		}
		return plainMessages(messages)
	}
	if left, right := normalize(continued), normalize(replayed); left != right {
		t.Errorf("整段重送的內容與執行緒不同：\n%s\n%s", left, right)
	}
	if !strings.Contains(normalize(replayed), `{"zebra":1,"alpha":`) || !strings.Contains(normalize(replayed), `" 進度 "`) {
		t.Error("重送時沒有保留原本的參數次序或空白")
	}
}

func TestClaudeThreadStartsOverWhenTheConversationChanges(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Model, *domain.ModelRequest)
		want   string
	}{
		{"沒有改變", func(*Model, *domain.ModelRequest) {}, "continue"},
		{"改寫較早的內容", func(_ *Model, r *domain.ModelRequest) { r.History[0].Content = "另一個開頭" }, "create"},
		{"改寫上一則回覆", func(_ *Model, r *domain.ModelRequest) { r.History[4].Content = "補充的說明" }, "create"},
		{"補上工具參數", func(_ *Model, r *domain.ModelRequest) {
			r.History[4].ToolCalls = []domain.ToolCall{{ID: "toolu_2", Name: "lookup", Arguments: map[string]any{"zebra": 2, "alpha": "<甲>", "plan": "p"}}}
		}, "create"},
		{"新的使用者要求", func(_ *Model, r *domain.ModelRequest) {
			r.History = append(r.History, domain.Message{Role: "user", Content: "下一個要求"})
		}, "continue"},
		{"使用者要求前有新的回覆", func(_ *Model, r *domain.ModelRequest) {
			r.History = append(r.History, domain.Message{Role: "assistant", Content: "內部訊息"}, domain.Message{Role: "user", Content: "下一個要求"})
		}, "create"},
		{"改變系統指示", func(_ *Model, r *domain.ModelRequest) { r.SystemPrompt += "。" }, "create"},
		{"改變工具", func(_ *Model, r *domain.ModelRequest) {
			r.Tools = append(r.Tools, domain.ToolDefinition{Name: "other"})
		}, "create"},
		{"停用工具", func(_ *Model, r *domain.ModelRequest) { r.ToolChoice = "none" }, "create"},
		{"改變思考程度", func(_ *Model, r *domain.ModelRequest) {
			r.History[len(r.History)-1].Metadata[domain.MessageThinkingMode] = "high"
		}, "create"},
		{"超過保留時間", func(m *Model, _ *domain.ModelRequest) {
			thread := m.threads.sessions["s"]
			thread.used -= int64(claudeThreadLifetime/time.Second) + 1
			m.threads.sessions["s"] = thread
		}, "create"},
		{"一次性的請求", func(_ *Model, r *domain.ModelRequest) { r.Metadata = map[string]any{"phase": "context_compaction"} }, "whole"},
		{"沒有對話 ID", func(_ *Model, r *domain.ModelRequest) { r.SessionID = "" }, "whole"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newThreadServer(t)
			m, request := threadModel(t, server.URL, true), threadRequest()
			threadStep(t, m, &request)
			threadStep(t, m, &request)
			changed := request
			changed.History = slices.Clone(request.History)
			test.change(m, &changed)
			threadStep(t, m, &changed)
			if last := server.kinds[len(server.kinds)-1]; len(server.kinds) != 3 || last != test.want {
				t.Fatalf("請求種類 %v，最後一次應為 %s", server.kinds, test.want)
			}
			if test.want == "whole" {
				// 一次性的請求不可取代主要對話的位置。
				if threadStep(t, m, &request); server.kinds[3] != "continue" {
					t.Errorf("主要對話沒有繼續使用執行緒：%v", server.kinds)
				}
				return
			}
			if test.name == "補上工具參數" && !strings.Contains(plainMessages(server.received[2].Messages), `"sig-2"`) {
				t.Error("改寫參數後遺失思考內容")
			}
			if threadStep(t, m, &changed); server.kinds[3] != "continue" {
				t.Errorf("重新建立後沒有接續：%v", server.kinds)
			}
		})
	}
}

func TestClaudeThreadFallsBackToTheWholeConversation(t *testing.T) {
	t.Run("過期後重新建立", func(t *testing.T) {
		server := newThreadServer(t)
		m, request := threadModel(t, server.URL, true), threadRequest()
		for step := range 8 {
			if step == 2 || step == 5 {
				clear(server.stored)
			}
			threadStep(t, m, &request)
		}
		// 中間成功接續過，因此兩次過期都只重新建立，不停用。
		if got := strings.Join(server.kinds, " "); got != "create continue continue create continue continue continue create continue continue" {
			t.Errorf("請求種類 %s", got)
		}
	})
	t.Run("上游無法保存這段對話", func(t *testing.T) {
		server := newThreadServer(t)
		server.reject = func(body threadBody) (int, string) {
			if body.Thread != nil && body.Thread.Type == "continue" {
				return http.StatusNotFound, "thread_not_found"
			}
			return 0, ""
		}
		m, request := threadModel(t, server.URL, true), threadRequest()
		for range 5 {
			threadStep(t, m, &request)
		}
		if got := strings.Join(server.kinds, " "); got != "create continue create continue whole whole whole" {
			t.Errorf("請求種類 %s", got)
		}
		if strings.Contains(server.betas[len(server.betas)-1], claudeThreadsBeta) {
			t.Error("停用後不應再送出 beta 標頭")
		}
	})
	t.Run("不接受執行緒", func(t *testing.T) {
		server := newThreadServer(t)
		server.reject = func(body threadBody) (int, string) {
			if body.Thread != nil {
				return http.StatusBadRequest, "thread_unsupported_request"
			}
			return 0, ""
		}
		m, request := threadModel(t, server.URL, true), threadRequest()
		for range 3 {
			threadStep(t, m, &request)
		}
		if got := strings.Join(server.kinds, " "); got != "create whole whole whole" {
			t.Errorf("請求種類 %s", got)
		}
	})
	t.Run("內容本身的錯誤照常回報", func(t *testing.T) {
		server := newThreadServer(t)
		m, request := threadModel(t, server.URL, true), threadRequest()
		threadStep(t, m, &request)
		server.reject = func(threadBody) (int, string) { return http.StatusBadRequest, "" }
		if _, err := m.Stream(context.Background(), request, nil); err == nil || strings.Join(server.kinds, " ") != "create continue create" {
			t.Errorf("%v %v", server.kinds, err)
		}
	})
	t.Run("停用一段時間後恢復", func(t *testing.T) {
		threads := claudeThreads{enabled: true, sessions: map[string]claudeThread{}}
		for age, want := range map[time.Duration]bool{claudeThreadLifetime + time.Minute: false, claudeThreadRefusal + time.Minute: true} {
			threads.sessions["s"] = claudeThread{refused: true, used: time.Now().Add(-age).Unix()}
			if _, active := threads.find(threadRequest()); active != want {
				t.Errorf("停用 %v 後：%t", age, active)
			}
		}
	})
	t.Run("對話過長時交由 Harness 縮短", func(t *testing.T) {
		server := newThreadServer(t)
		m, request := threadModel(t, server.URL, true), threadRequest()
		threadStep(t, m, &request)
		server.message = "prompt is too long: 210000 tokens > 200000 maximum"
		server.reject = func(threadBody) (int, string) { return http.StatusBadRequest, "" }
		if _, err := m.Stream(context.Background(), request, nil); err == nil || strings.Join(server.kinds, " ") != "create continue" {
			t.Errorf("%v %v", server.kinds, err)
		}
	})
	t.Run("重複的工具 ID", func(t *testing.T) {
		server := newThreadServer(t)
		server.replies = []string{`[{"type":"text","text":" 說明 "},{"type":"tool_use","id":"same","name":"lookup","input":{"b":1,"a":2}}]`}
		m, request := threadModel(t, server.URL, true), threadRequest()
		for range 3 {
			threadStep(t, m, &request)
		}
		// 第二則回覆的 ID 與第一則重複，送出時必須改寫，與上游保存的內容不同。
		if got := strings.Join(server.kinds, " "); got != "create continue create" {
			t.Errorf("請求種類 %s", got)
		}
		if sent := plainMessages(server.received[2].Messages); strings.Count(sent, `"id":"same"`) != 1 || strings.Count(sent, `"tool_use_id":"same"`) != 1 {
			t.Errorf("重複的 ID 沒有改寫：%s", sent)
		}
	})
	t.Run("思考簽章失效", func(t *testing.T) {
		server := newThreadServer(t)
		m, request := threadModel(t, server.URL, true), threadRequest()
		threadStep(t, m, &request)
		server.message = "messages.1.content.0: Invalid `signature` in `thinking` block"
		server.reject = func(body threadBody) (int, string) {
			if strings.Contains(plainMessages(body.Messages), `"signature"`) || body.Thread.Type == "continue" {
				return http.StatusBadRequest, ""
			}
			return 0, ""
		}
		threadStep(t, m, &request)
		if got := strings.Join(server.kinds, " "); got != "create continue create create" {
			t.Errorf("請求種類 %s", got)
		}
	})
	t.Run("拒答與截斷", func(t *testing.T) {
		for _, stop := range []string{"refusal", "max_tokens"} {
			server := newThreadServer(t)
			m, request := threadModel(t, server.URL, true), threadRequest()
			server.stop = stop
			if _, err := m.Stream(context.Background(), request, nil); err != nil {
				t.Fatal(err)
			}
			if _, found := m.threads.sessions["s"]; found {
				t.Errorf("%s 之後不可接續", stop)
			}
		}
	})
}

func TestClaudeThreadsAreOptional(t *testing.T) {
	for _, test := range []struct {
		endpoint string
		enabled  bool
		want     bool
	}{{"https://api.anthropic.com", true, true}, {"https://api.anthropic.com", false, false}, {"https://example.com", true, false}} {
		m, err := New(Config{UseClaude: true, BaseURL: test.endpoint, Model: "synthetic", APIKey: "synthetic", MessageThreads: test.enabled})
		if err != nil {
			t.Fatal(err)
		}
		if _, active := m.threads.find(threadRequest()); active != test.want {
			t.Errorf("%+v：%t", test, active)
		}
	}
	server := newThreadServer(t)
	m, request := threadModel(t, server.URL, false), threadRequest()
	for range 2 {
		response := threadStep(t, m, &request)
		if response.Continuation == nil || response.Continuation.Protocol != claudeContinuationProtocol {
			t.Error("沒有使用執行緒時不必保存整則回覆")
		}
	}
	if !slices.Equal(server.kinds, []string{"whole", "whole"}) || server.betas[1] != "" {
		t.Errorf("未開啟時不應使用執行緒：%v %v", server.kinds, server.betas)
	}
}

func TestClaudeThreadsAreBounded(t *testing.T) {
	var threads claudeThreads
	for index := range claudeThreadLimit + 10 {
		threads.store(fmt.Sprint(index), claudeThread{id: "x"})
		entry := threads.sessions[fmt.Sprint(index)]
		entry.used -= int64(claudeThreadLimit - index)
		if !entry.expired(time.Now().Unix()) {
			threads.sessions[fmt.Sprint(index)] = entry
		}
	}
	if len(threads.sessions) != claudeThreadLimit {
		t.Errorf("保留 %d 個對話", len(threads.sessions))
	}
	if _, found := threads.sessions[fmt.Sprint(claudeThreadLimit+9)]; !found {
		t.Error("移除了最新的對話")
	}
}
