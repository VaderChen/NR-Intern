package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestClaudePrefixBindingSmoke(t *testing.T) {
	m, err := New(Config{UseClaude: true, BaseURL: "https://example.invalid/v1", Model: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	tool := domain.ToolDefinition{Name: "lookup", Description: "查詢", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}
	base := domain.ModelRequest{SystemPrompt: "固定系統", Tools: []domain.ToolDefinition{tool}, UserPrompt: "查詢"}
	body, err := m.claudeRequest(base, "synthetic", true)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := claudeRequestPrefixHash(body)
	if err != nil {
		t.Fatal(err)
	}
	state := &domain.ModelContinuation{Protocol: "claude-messages", Scope: m.continuationScope, Model: "synthetic", PrefixHash: hash, Items: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"摘要","signature":"synthetic-signature"}`)}}
	for _, scenario := range []string{"unchanged", "system", "phase", "context", "tools", "history", "compacted", "legacy", "foreign"} {
		t.Run(scenario, func(t *testing.T) {
			req := domain.ModelRequest{SystemPrompt: base.SystemPrompt, Tools: []domain.ToolDefinition{tool}, History: []domain.Message{{Role: "user", Content: "查詢"}, {Role: "assistant", Continuation: state.Clone(), ToolCalls: []domain.ToolCall{{ID: "call", Name: "lookup", Arguments: map[string]any{}}}}, {Role: "tool", ToolCallID: "call", Content: "結果"}}}
			switch scenario {
			case "system":
				req.SystemPrompt = "已改變"
			case "phase":
				req.PhasePrompt = "現在收尾"
			case "context":
				req.ContextPrompt = "新的記憶"
			case "tools":
				req.Tools[0].Description = "新工具定義"
			case "history":
				req.History[0].Content = "不同問題"
			case "compacted":
				req.History = req.History[1:]
			case "legacy":
				req.History[1].Continuation.PrefixHash = ""
			case "foreign":
				req.History[1].Continuation.Scope = "other"
			}
			data, err := m.claudeRequest(req, "synthetic", false)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "synthetic-signature") != (scenario == "unchanged") {
				t.Fatal("思考狀態的前綴綁定不正確")
			}
			var payload struct {
				Messages []claudeMessage `json:"messages"`
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			calls, results := 0, 0
			for _, message := range payload.Messages {
				for _, block := range message.Content {
					if block.Type == "tool_use" {
						calls++
					}
					if block.Type == "tool_result" {
						results++
					}
				}
			}
			if calls != 1 || results != 1 {
				t.Fatal("移除失效思考時破壞工具結果配對")
			}
			if state.PrefixHash != hash {
				t.Fatal("污染原始續接狀態")
			}
		})
	}
}

// 只有無法從紀錄還原的回覆才保存全部區塊；空白文字不送回。
func TestClaudeKeepsWholeRepliesOnlyWhenNeeded(t *testing.T) {
	thinking, text, call := `{"type":"thinking","thinking":"","signature":"s"}`, `{"type":"text","text":"說明"}`, `{"type":"tool_use","id":"call","name":"lookup","input":{"b":1,"a":2}}`
	for _, test := range []struct {
		blocks   []string
		exact    bool
		protocol string
		items    int
	}{
		{[]string{thinking, text, call}, false, claudeContinuationProtocol, 1},
		{[]string{thinking, thinking, text}, true, claudeContinuationProtocol, 2},
		{[]string{thinking, text, call}, true, claudeContentProtocol, 3},
		{[]string{thinking, `{"type":"text","text":""}`, text}, true, claudeContinuationProtocol, 1},
		{[]string{thinking, text, `{"type":"text","text":""}`, thinking, call}, false, claudeContentProtocol, 4},
		{[]string{text, text}, false, claudeContentProtocol, 2},
		{[]string{text}, true, "", 0},
		{[]string{searchCall, searchResult, text}, false, claudeContentProtocol, 3},
		{[]string{searchAnswer}, false, claudeContentProtocol, 1},
		{[]string{`{"type":"text","text":" 說明"}`}, true, claudeContentProtocol, 1},
		{[]string{`{"type":"text","text":" 說明"}`}, false, "", 0},
	} {
		body := `{"type":"message","id":"msg","content":[` + strings.Join(test.blocks, ",") + `],"stop_reason":"end_turn"}`
		response, _, err := decodeReply(strings.NewReader(body), false, test.exact, "synthetic", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		protocol, items := "", 0
		if state := response.Continuation; state != nil {
			protocol, items = state.Protocol, len(state.Items)
		}
		if protocol != test.protocol || items != test.items {
			t.Errorf("%v exact=%t：%q %d", test.blocks, test.exact, protocol, items)
		}
	}
}

// 交錯的區塊不能重新排列；另外保存整則回覆，之後照原本的次序送回。
func TestClaudeInterleavedThinkingKeepsItsOrder(t *testing.T) {
	body := `{"type":"message","id":"msg","content":[{"type":"text","text":"先說明"},{"type":"thinking","thinking":"摘要","signature":"synthetic-signature"},{"type":"tool_use","id":"call","name":"lookup","input":{"b":1,"a":2}}],"stop_reason":"tool_use"}`
	response, id, err := decodeReply(strings.NewReader(body), false, false, "synthetic", "", nil)
	if err != nil || id != "msg" || len(response.ToolCalls) != 1 || response.Content != "先說明" {
		t.Fatalf("%+v %q %v", response, id, err)
	}
	state := response.Continuation
	if state == nil || state.Protocol != claudeContentProtocol || len(state.Items) != 3 {
		t.Fatalf("沒有保存整則回覆：%+v", state)
	}
	if extra := state.Bytes(); extra <= 0 || extra >= len(state.Items[0])+len(state.Items[1])+len(state.Items[2]) {
		t.Errorf("估計上下文時重複計算文字與參數：%d", extra)
	}
	m, err := New(Config{UseClaude: true, BaseURL: "https://example.invalid", Model: "synthetic", APIKey: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	request := domain.ModelRequest{History: []domain.Message{{Role: "user", Content: "開始"}}}
	encode := func(request domain.ModelRequest) (string, string) {
		body, hash, _, err := m.encodeClaudeRequest(request, m.messages(request, &callEncoder{raw: true}), "synthetic", false, encodedItems[claudeMessage]{})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(body.reader())
		return string(data), hash
	}
	_, state.PrefixHash = encode(request)
	state.Scope, state.Model = m.continuationScope, "synthetic"
	reply := domain.Message{Role: "assistant", Content: response.Content, ToolCalls: response.ToolCalls, Continuation: state}
	request.History = append(request.History, reply, domain.Message{Role: "tool", ToolCallID: "call", Content: "結果"})
	whole := `[{"type":"text","text":"先說明"},{"thinking":"摘要","signature":"synthetic-signature","type":"thinking"},{"type":"tool_use","id":"call","name":"lookup","input":{"b":1,"a":2}}]`
	if sent, _ := encode(request); !strings.Contains(sent, whole) {
		t.Errorf("沒有照原順序送回：%s", sent)
	}
	// 改寫過的回覆、不同的前綴與已拒收的狀態都改由紀錄組出，工具呼叫仍與結果成對。
	for name, change := range map[string]func(*domain.ModelRequest){
		"改寫文字": func(r *domain.ModelRequest) { r.History[1].Content = "改寫後的說明" },
		"改寫參數": func(r *domain.ModelRequest) {
			r.History[1].ToolCalls = []domain.ToolCall{{ID: "call", Name: "lookup", Arguments: map[string]any{"a": 3}}}
		},
		"不同前綴": func(r *domain.ModelRequest) { r.History[0].Content = "另一個開頭" },
		"已拒收":  func(r *domain.ModelRequest) { m.rejectContinuations(r.History, "synthetic", claudeContentProtocol) },
	} {
		changed := request
		changed.History = slices.Clone(request.History)
		change(&changed)
		if sent, _ := encode(changed); strings.Contains(sent, "synthetic-signature") || strings.Count(sent, `"id":"call"`) != 1 || !strings.Contains(sent, `"tool_use_id":"call"`) {
			t.Errorf("%s：%s", name, sent)
		}
		m.rejectedContinuations.Clear()
	}
}
