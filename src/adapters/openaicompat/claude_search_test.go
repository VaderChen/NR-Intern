package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const (
	searchCall   = `{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"合成  查詢"},"caller":{"type":"direct"}}`
	searchResult = `{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","caller":{"type":"direct"},"content":[{"type":"web_search_result","url":"https://example.com/a","title":"甲 <b>","encrypted_content":"Eqg+/==","page_age":"2026"}]}`
	searchAnswer = `{"type":"text","text":"結論","citations":[{"type":"web_search_result_location","url":"https://example.com/a(1)","title":"甲 [x]\n<b>","encrypted_index":"Eo8==","cited_text":"原文"},{"type":"web_search_result_location","url":"https://example.com/a(1)","title":"甲","encrypted_index":"Eo9==","cited_text":"原文二"},{"type":"web_search_result_location","url":"ftp://example.com/c","title":"乙","encrypted_index":"E","cited_text":"丙"}]}`
	searchList   = "\n\n來源：\n\n1. [甲 \\[x\\] \\<b>](https://example.com/a%281%29)"
)

// searchServer 依序回覆指定的內容；每一份回覆是區塊清單、停止原因與最後的用量。
type searchServer struct {
	*httptest.Server
	replies []searchReply
	bodies  []map[string]json.RawMessage
	raw     []string
}

type searchReply struct {
	blocks []string
	stop   string
	usage  string
	status int
	error  string
}

func newSearchServer(t *testing.T, streaming bool, replies ...searchReply) *searchServer {
	s := &searchServer{replies: replies}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		if err := json.Unmarshal(data, &body); err != nil {
			t.Error(err)
		}
		s.bodies, s.raw = append(s.bodies, body), append(s.raw, string(data))
		reply := s.replies[min(len(s.bodies), len(s.replies))-1]
		if reply.status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(reply.status)
			fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, reply.error)
			return
		}
		usage := firstText(reply.usage, `{"input_tokens":100,"output_tokens":5}`)
		id := fmt.Sprintf("msg_%d", len(s.bodies))
		if !streaming {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"type":"message","id":%q,"content":[%s],"stop_reason":%q,"usage":%s}`, id, strings.Join(reply.blocks, ","), reply.stop, usage)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(format string, values ...any) { fmt.Fprintf(w, "data: "+format+"\n\n", values...) }
		send(`{"type":"message_start","message":{"id":%q,"usage":{"input_tokens":%d,"output_tokens":1}}}`, id, 40*len(s.bodies))
		for index, block := range reply.blocks {
			var value map[string]json.RawMessage
			_ = json.Unmarshal([]byte(block), &value)
			var deltas []string
			switch string(value["type"]) {
			case `"text"`:
				deltas = append(deltas, `{"type":"text_delta","text":`+string(value["text"])+`}`)
				var citations []json.RawMessage
				_ = json.Unmarshal(value["citations"], &citations)
				for _, citation := range citations {
					deltas = append(deltas, `{"type":"citations_delta","citation":`+string(citation)+`}`)
				}
				value["text"] = json.RawMessage(`""`)
				delete(value, "citations")
			case `"server_tool_use"`, `"tool_use"`:
				input, _ := json.Marshal(string(value["input"]))
				deltas = append(deltas, `{"type":"input_json_delta","partial_json":`+string(input)+`}`)
				value["input"] = json.RawMessage(`{}`)
			}
			start, _ := json.Marshal(value)
			send(`{"type":"content_block_start","index":%d,"content_block":%s}`, index, start)
			for _, delta := range deltas {
				send(`{"type":"content_block_delta","index":%d,"delta":%s}`, index, delta)
			}
			send(`{"type":"content_block_stop","index":%d}`, index)
		}
		send(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":%s}`, reply.stop, usage)
		send(`{"type":"message_stop"}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func searchModel(t *testing.T, url string, streaming bool) *Model {
	m := threadModel(t, url, false)
	m.webSearch, m.disableStreaming = true, !streaming
	return m
}

// searchStream 送出請求並收集顯示給使用者的文字與進度。
func searchStream(t *testing.T, m *Model, request domain.ModelRequest) (response domain.ModelResponse, text string, progress []string) {
	t.Helper()
	response, err := m.Stream(context.Background(), request, func(event domain.ModelEvent) error {
		switch event.Type {
		case domain.ModelEventTextDelta:
			text += event.Delta
		case domain.ModelEventProgress:
			progress = append(progress, event.Delta)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return response, text, progress
}

// sentReply 回傳請求中第一則回覆的內容，移除快取斷點並依欄位名稱排序。
func sentReply(t *testing.T, body map[string]json.RawMessage) string {
	t.Helper()
	var messages []struct {
		Role    string
		Content []map[string]any
	}
	if err := json.Unmarshal(body["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.Role == "assistant" {
			for _, block := range message.Content {
				delete(block, "cache_control")
			}
			data, _ := json.Marshal(message.Content)
			return string(data)
		}
	}
	return ""
}

func normalized(t *testing.T, blocks ...string) string {
	t.Helper()
	var values []map[string]any
	if err := json.Unmarshal([]byte("["+strings.Join(blocks, ",")+"]"), &values); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(values)
	return string(data)
}

func TestClaudeSearchShowsSourcesAndReplaysTheReply(t *testing.T) {
	thinking := `{"type":"thinking","thinking":"","signature":"sig"}`
	blocks := []string{thinking, `{"type":"text","text":"先查一下。"}`, searchCall, searchResult, `{"type":"text","text":"根據資料，"}`, searchAnswer, `{"type":"text","text":"。"}`}
	for _, streaming := range []bool{true, false} {
		server := newSearchServer(t, streaming, searchReply{blocks: blocks, stop: "end_turn", usage: `{"input_tokens":300,"output_tokens":20,"server_tool_use":{"web_search_requests":1}}`})
		m, request := searchModel(t, server.URL, streaming), threadRequest()
		response, text, progress := searchStream(t, m, request)
		if want := "先查一下。\n\n根據資料，結論 [1]。" + searchList; response.Content != want || text != want {
			t.Fatalf("串流 %t：\n%q\n%q", streaming, response.Content, text)
		}
		if !slices.Contains(progress, "正在搜尋網路：合成 查詢") || response.Usage.WebSearches != 1 || response.Usage.InputTokens != 300 {
			t.Errorf("%v %+v", progress, response.Usage)
		}
		// 用量是多次推論的合計；上下文長度以請求本身為準，非串流時上游沒有提供。
		if want := map[bool]int{true: 40, false: 0}[streaming]; response.Usage.RequestTokens != want {
			t.Errorf("請求長度 %d", response.Usage.RequestTokens)
		}
		var tools []map[string]any
		if err := json.Unmarshal(server.bodies[0]["tools"], &tools); err != nil || len(tools) != 2 || tools[1]["type"] != "web_search_20250305" || tools[1]["max_uses"] != float64(claudeSearchLimit) || tools[1]["cache_control"] == nil {
			t.Errorf("工具清單 %v %v", tools, err)
		}
		// 對話紀錄存檔再讀回後，仍須逐項送回搜尋結果與引用。
		data, _ := json.Marshal(response.Continuation)
		var restored domain.ModelContinuation
		if err := json.Unmarshal(data, &restored); err != nil {
			t.Fatal(err)
		}
		request.History = append(request.History, domain.Message{Role: "assistant", Content: response.Content, Continuation: &restored}, domain.Message{Role: "user", Content: "繼續"})
		searchStream(t, m, request)
		if got, want := sentReply(t, server.bodies[1]), normalized(t, blocks...); got != want {
			t.Errorf("串流 %t 送回的內容不同：\n%s\n%s", streaming, got, want)
		}
		// 改用其他模型時只送出文字，來源仍在其中。
		request.Model = "other"
		searchStream(t, m, request)
		if got := sentReply(t, server.bodies[2]); strings.Contains(got, "srvtoolu") || !strings.Contains(got, "https://example.com/a%281%29") {
			t.Errorf("其他模型收到 %s", got)
		}
	}
}

func TestClaudeSearchContinuesAPausedTurn(t *testing.T) {
	first := []string{`{"type":"thinking","thinking":"想","signature":"sig"}`, `{"type":"text","text":"先查一下。"}`, searchCall}
	second := []string{searchResult, searchAnswer}
	server := newSearchServer(t, true,
		searchReply{blocks: first, stop: "pause_turn", usage: `{"input_tokens":100,"output_tokens":5}`},
		searchReply{status: 529, error: "overloaded"},
		searchReply{blocks: second, stop: "end_turn", usage: `{"input_tokens":250,"output_tokens":7,"server_tool_use":{"web_search_requests":1}}`},
	)
	m, request := searchModel(t, server.URL, true), threadRequest()
	m.maxAttempts, m.threads.enabled = 2, true
	response, text, _ := searchStream(t, m, request)
	if want := "先查一下。\n\n結論 [1]" + searchList; response.Content != want || text != want || response.Reasoning != "想" {
		t.Fatalf("%q\n%q\n%q", response.Content, text, response.Reasoning)
	}
	if usage := response.Usage; usage.InputTokens != 350 || usage.OutputTokens != 12 || usage.RequestTokens != 40 || usage.WebSearches != 1 {
		t.Errorf("用量 %+v", usage)
	}
	var messages []struct{ Role string }
	_ = json.Unmarshal(server.bodies[2]["messages"], &messages)
	if len(server.bodies) != 3 || messages[len(messages)-1].Role != "assistant" || sentReply(t, server.bodies[2]) != normalized(t, first...) || server.bodies[2]["thread"] != nil {
		t.Errorf("接續時應原樣送回暫停的回覆：%s", server.raw[len(server.raw)-1])
	}
	// 兩段屬於同一則回覆，之後一起送回；思考簽章綁定在回覆開始前的內容。
	request.History = append(request.History, domain.Message{Role: "assistant", Content: response.Content, Continuation: response.Continuation}, domain.Message{Role: "user", Content: "繼續"})
	searchStream(t, m, request)
	if got, want := sentReply(t, server.bodies[3]), normalized(t, append(slices.Clone(first), second...)...); got != want {
		t.Errorf("送回的內容不同：\n%s\n%s", got, want)
	}

	// 一直暫停時不會無限接續；沒有結果的搜尋不保留。
	endless := newSearchServer(t, true, searchReply{blocks: []string{`{"type":"text","text":"段"}`, searchCall}, stop: "pause_turn"})
	response, _, _ = searchStream(t, searchModel(t, endless.URL, true), threadRequest())
	if len(endless.bodies) != claudePauseLimit+1 || response.StopReason != "stop" || response.Content != strings.Repeat("段", claudePauseLimit+1) || strings.Contains(fmt.Sprintf("%s", response.Continuation.Items), "server_tool_use") {
		t.Errorf("%d 次請求：%+v", len(endless.bodies), response)
	}
}

func TestClaudeSearchDropsAPendingSearchBesideATool(t *testing.T) {
	call := `{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"a":1}}`
	server := newSearchServer(t, true, searchReply{blocks: []string{searchCall, call}, stop: "tool_use"})
	m, request := searchModel(t, server.URL, true), threadRequest()
	m.threads.enabled = true
	response := threadStep(t, m, &request)
	if len(response.ToolCalls) != 1 {
		t.Fatalf("%+v", response)
	}
	threadStep(t, m, &request)
	if got := sentReply(t, server.bodies[1]); got != normalized(t, call) {
		t.Errorf("沒有結果的搜尋不可送回：%s", got)
	}
	if !strings.Contains(server.raw[1], `"thread":{"type":"create"}`) {
		t.Error("移除區塊後與上游保存的回覆不同，必須重新建立執行緒")
	}
}

func TestClaudeSearchReportsFailures(t *testing.T) {
	failed := `{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_search_tool_result_error","error_code":"max_uses_exceeded"}}`
	server := newSearchServer(t, true, searchReply{blocks: []string{searchCall, failed, `{"type":"text","text":"無法搜尋"}`}, stop: "end_turn"})
	response, _, progress := searchStream(t, searchModel(t, server.URL, true), threadRequest())
	if !slices.Contains(progress, "網路搜尋沒有成功（max_uses_exceeded）") || response.Content != "無法搜尋" {
		t.Errorf("%v %q", progress, response.Content)
	}

	disabled := newSearchServer(t, true, searchReply{status: 400, error: "Web search is not enabled for this organization"}, searchReply{blocks: []string{`{"type":"text","text":"回答"}`}, stop: "end_turn"})
	m := searchModel(t, disabled.URL, true)
	response, _, progress = searchStream(t, m, threadRequest())
	searchStream(t, m, threadRequest())
	if response.Content != "回答" || len(progress) == 0 || len(disabled.bodies) != 3 || !strings.Contains(disabled.raw[0], "web_search") || strings.Contains(disabled.raw[1]+disabled.raw[2], "web_search") {
		t.Errorf("停用搜尋時應改送沒有搜尋的請求：%v %q", progress, response.Content)
	}

	// 移除搜尋後仍被拒絕時不再重送；與搜尋無關的錯誤照常回報。
	refused := newSearchServer(t, true, searchReply{status: 400, error: "Web search is not enabled"})
	if _, err := searchModel(t, refused.URL, true).Stream(context.Background(), threadRequest(), nil); err == nil || len(refused.bodies) != 2 {
		t.Errorf("%d 次請求：%v", len(refused.bodies), err)
	}
	other := newSearchServer(t, true, searchReply{status: 400, error: "messages: invalid"})
	m = searchModel(t, other.URL, true)
	if _, err := m.Stream(context.Background(), threadRequest(), nil); err == nil || m.searchRejected.Load() || len(other.bodies) != 1 {
		t.Errorf("%v", err)
	}
}

func TestClaudeSearchIsOptional(t *testing.T) {
	for _, test := range []struct {
		endpoint string
		enabled  bool
		change   func(*domain.ModelRequest)
		want     bool
	}{
		{"https://api.anthropic.com", true, func(*domain.ModelRequest) {}, true},
		{"https://api.anthropic.com", false, func(*domain.ModelRequest) {}, false},
		{"https://example.com", true, func(*domain.ModelRequest) {}, false},
		{"https://api.anthropic.com", true, func(r *domain.ModelRequest) { r.Metadata = map[string]any{"phase": "context_compaction"} }, false},
		{"https://api.anthropic.com", true, func(r *domain.ModelRequest) { r.SessionID = "" }, false},
		{"https://api.anthropic.com", true, func(r *domain.ModelRequest) { r.Tools = nil }, false},
		{"https://api.anthropic.com", true, func(r *domain.ModelRequest) { r.Tools = append(r.Tools, domain.ToolDefinition{Name: "web_search"}) }, false},
	} {
		m, err := New(Config{UseClaude: true, BaseURL: test.endpoint, Model: "synthetic", APIKey: "synthetic", WebSearch: test.enabled})
		if err != nil {
			t.Fatal(err)
		}
		request := threadRequest()
		test.change(&request)
		body, _, _, err := m.encodeClaudeRequest(request, m.messages(request, &callEncoder{raw: true}), "synthetic", false, encodedItems[claudeMessage]{})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(body.reader())
		if strings.Contains(string(data), "web_search_20250305") != test.want || body.searches != test.want {
			t.Errorf("%+v：%t", test, body.searches)
		}
	}
}
