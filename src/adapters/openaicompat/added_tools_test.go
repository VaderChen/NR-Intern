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

func harnessNoteWith(content string, metadata map[string]any) domain.Message {
	metadata["phase"] = domain.MessagePhaseHarnessNote
	return domain.Message{Role: "user", Content: content, Metadata: metadata}
}

func namedTool(name string) *domain.ToolDefinition {
	return &domain.ToolDefinition{Name: name, Description: "說明 " + name, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}
}

// addedToolsRequest 有兩次新增：第一次之後模型已經回覆，第二次在最後；中間那次同時切換思考程度。
func addedToolsRequest() domain.ModelRequest {
	return domain.ModelRequest{SessionID: "s", SystemPrompt: "指示", ThinkingMode: "high", BaseThinkingMode: "medium",
		Tools: []domain.ToolDefinition{*namedTool("first")},
		History: []domain.Message{
			{Role: "user", Content: "第一題"},
			{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "first", Arguments: map[string]any{}}}},
			{Role: "tool", ToolCallID: "call_1", Content: "結果"},
			harnessNoteWith("註記一", map[string]any{domain.MessageAddedTools: []*domain.ToolDefinition{namedTool("second"), namedTool("third")}, domain.MessageThinkingMode: "high"}),
			{Role: "user", Content: "插入的訊息"},
			{Role: "assistant", Content: "回答"},
			harnessNoteWith("註記二", map[string]any{domain.MessageAddedTools: []*domain.ToolDefinition{namedTool("fourth")}}),
		}}
}

type recordedRequest struct {
	Tools        []map[string]any    `json:"tools"`
	OutputConfig *claudeOutputConfig `json:"output_config"`
	Reasoning    map[string]any      `json:"reasoning"`
	Input        []map[string]any    `json:"input"`
	Messages     []struct {
		Role         string              `json:"role"`
		Content      []map[string]any    `json:"content"`
		OutputConfig *claudeOutputConfig `json:"output_config"`
	} `json:"messages"`
	beta string
}

func (r recordedRequest) toolNames() string {
	var names []string
	for _, tool := range r.Tools {
		names = append(names, fmt.Sprint(tool["name"]))
	}
	return strings.Join(names, ",")
}

// recordRequests 依序送出兩次相同的請求；reject 回傳非空字串時，以 400 與該內容拒收。
func recordRequests(t *testing.T, config Config, official bool, answer string, reject func(recordedRequest) string) ([]recordedRequest, *Model) {
	t.Helper()
	var received []recordedRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value := recordedRequest{beta: r.Header.Get("anthropic-beta")}
		if err := json.NewDecoder(r.Body).Decode(&value); err != nil {
			t.Error(err)
		}
		received = append(received, value)
		if body := reject(value); body != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, body)
			return
		}
		io.WriteString(w, answer)
	}))
	defer server.Close()
	config.BaseURL, config.Model, config.MaxAttempts = server.URL, "synthetic", 1
	m, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	m.officialClaude, m.officialOpenAI = official, official
	for range 2 {
		if _, err := m.Stream(context.Background(), addedToolsRequest(), nil); err != nil {
			t.Fatal(err)
		}
	}
	// 拒收後立即重送的內容，必須與之後的請求相同。
	resent, last := received[len(received)-2], received[len(received)-1]
	if resent.toolNames() != last.toolNames() || len(resent.Input) != len(last.Input) || len(resent.Messages) != len(last.Messages) || fmt.Sprint(resent.Reasoning) != fmt.Sprint(last.Reasoning) {
		t.Errorf("重送的工具 %s，之後的請求 %s", resent.toolNames(), last.toolNames())
	}
	return received, m
}

func TestClaudeToolsAddedMidConversation(t *testing.T) {
	refuse := func(message string) string {
		return `{"type":"error","error":{"type":"invalid_request_error","message":"` + message + `"}}`
	}
	never := func(recordedRequest) string { return "" }
	for _, test := range []struct {
		name          string
		official      bool
		reject        func(recordedRequest) string
		requests      int
		tools, effort bool
	}{
		{"official", true, never, 2, true, true},
		{"compatible", false, never, 2, false, false},
		{"tools_rejected", true, func(r recordedRequest) string {
			if strings.Contains(r.beta, claudeInlineToolsBeta) {
				return refuse("messages.4.content.0: tool_addition is not supported on this model")
			}
			return ""
		}, 3, false, true},
		{"role_rejected", true, func(r recordedRequest) string {
			for index, message := range r.Messages {
				if message.Role == "system" {
					return refuse(fmt.Sprintf("messages.%d.role: Input should be 'user' or 'assistant'", index))
				}
			}
			return ""
		}, 4, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			received, m := recordRequests(t, Config{UseClaude: true, DisableStreaming: true}, test.official,
				`{"type":"message","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn"}`, test.reject)
			if len(received) != test.requests {
				t.Fatalf("送出 %d 次請求，預期 %d", len(received), test.requests)
			}
			if capabilities := m.Capabilities(""); capabilities.AddedTools != test.tools || capabilities.ThinkingChanges != test.effort {
				t.Errorf("能力回報與實際行為不同：%+v", capabilities)
			}
			last := received[len(received)-1]
			if strings.Contains(last.beta, claudeInlineToolsBeta) != test.tools || strings.Contains(last.beta, claudeEffortBeta) != test.effort {
				t.Errorf("beta 功能不符：%q", last.beta)
			}
			if want := map[bool]string{true: "medium", false: "high"}[test.effort]; last.OutputConfig.Effort != want {
				t.Errorf("請求層級的程度 = %s，應為 %s", last.OutputConfig.Effort, want)
			}
			var shape []string
			for index, message := range last.Messages {
				entry := message.Role
				for _, block := range message.Content {
					if block["type"] != "tool_addition" {
						continue
					}
					tool := block["tool"].(map[string]any)
					definition := tool["definition"].(map[string]any)
					if tool["type"] != "tool_definition" || definition["description"] == "" || definition["input_schema"] == nil {
						t.Errorf("定義不完整：%v", block)
					}
					entry += ":" + fmt.Sprint(definition["name"])
				}
				if message.OutputConfig != nil {
					entry += ":effort"
				}
				shape = append(shape, entry)
				// 有內容的 system 訊息必須接在 user 之後，後面只能是 assistant 或結尾。
				if message.Role == "system" && len(message.Content) > 0 && index+1 < len(last.Messages) && last.Messages[index+1].Role != "assistant" {
					t.Errorf("第 %d 則的位置不符規定", index)
				}
			}
			if !test.tools {
				if names := last.toolNames(); names != "first,second,third,fourth" {
					t.Errorf("應直接列出全部工具：%s", names)
				}
				if joined := strings.Join(shape, " "); strings.Contains(joined, "system:second") || strings.Contains(joined, "effort") != test.effort {
					t.Errorf("訊息 %s", joined)
				}
				return
			}
			if last.toolNames() != "first" || strings.Join(shape, " ") != "user assistant user system:effort user system:second:third assistant user system:fourth" {
				t.Errorf("工具 %s、訊息 %v", last.toolNames(), shape)
			}
			// 每個新工具各占一個區塊，前一則也要標記，上游才找得到上一次寫入的內容。
			for _, message := range last.Messages[len(last.Messages)-2:] {
				if message.Content[len(message.Content)-1]["cache_control"] == nil {
					t.Error("最後兩則訊息應有快取斷點")
				}
			}
		})
	}
}

func TestResponsesToolsAndEffortAddedMidConversation(t *testing.T) {
	const answer = "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"好\"}]}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n"
	refuse := func(kinds ...string) func(recordedRequest) string {
		return func(r recordedRequest) string {
			for _, kind := range kinds {
				if index := slices.IndexFunc(r.Input, func(item map[string]any) bool { return item["type"] == kind }); index >= 0 {
					return fmt.Sprintf(`{"error":{"message":"Invalid value: '%s'.","type":"invalid_request_error","param":"input[%d].type","code":"invalid_value"}}`, kind, index)
				}
			}
			return ""
		}
	}
	for _, test := range []struct {
		name          string
		official      bool
		reject        func(recordedRequest) string
		requests      int
		tools, effort bool
	}{
		{"official", true, refuse(), 2, true, true},
		{"compatible", false, refuse(), 2, false, false},
		{"tools_rejected", true, refuse(codexAdditionalTools), 3, false, true},
		{"effort_rejected", true, refuse(codexConfigUpdate), 3, true, false},
		{"both_rejected", true, refuse(codexAdditionalTools, codexConfigUpdate), 4, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			received, m := recordRequests(t, Config{UseResponses: true}, test.official, answer, test.reject)
			if len(received) != test.requests {
				t.Fatalf("送出 %d 次請求，預期 %d", len(received), test.requests)
			}
			if capabilities := m.Capabilities(""); capabilities.AddedTools != test.tools || capabilities.ThinkingChanges != test.effort {
				t.Errorf("能力回報與實際行為不同：%+v", capabilities)
			}
			last := received[len(received)-1]
			if want := map[bool]string{true: "medium", false: "high"}[test.effort]; last.Reasoning["effort"] != want {
				t.Errorf("請求層級的程度 = %v，應為 %s", last.Reasoning["effort"], want)
			}
			if want := map[bool]string{true: "first", false: "first,second,third,fourth"}[test.tools]; last.toolNames() != want {
				t.Errorf("工具清單 = %s，應為 %s", last.toolNames(), want)
			}
			var added []string
			for index, item := range last.Input {
				switch item["type"] {
				case codexConfigUpdate:
					if !test.effort || fmt.Sprint(item["reasoning"]) != "map[effort:high]" || last.Input[index+1]["role"] != "user" {
						t.Errorf("程度更新不符：%v", item)
					}
					added = append(added, "effort")
				case codexAdditionalTools:
					if item["role"] != "developer" {
						t.Errorf("角色不符：%v", item)
					}
					for _, value := range item["tools"].([]any) {
						tool := value.(map[string]any)
						if tool["type"] != "function" || tool["parameters"] == nil {
							t.Errorf("定義不完整：%v", tool)
						}
						added = append(added, fmt.Sprint(tool["name"]))
					}
				}
			}
			var want []string
			if test.effort {
				want = append(want, "effort")
			}
			if test.tools {
				want = append(want, "second", "third", "fourth")
			}
			if !slices.Equal(added, want) {
				t.Errorf("中途更新 = %v，應為 %v", added, want)
			}
		})
	}
}

// 相容服務可能忽略看不懂的內容，模型就看不到工具，因此只對官方端點生效。
func TestAddedToolsOnlyOnOfficialEndpoints(t *testing.T) {
	for _, test := range []struct {
		config Config
		want   bool
	}{
		{Config{UseClaude: true, BaseURL: "https://api.anthropic.com/v1"}, true},
		{Config{UseClaude: true, BaseURL: "https://proxy.example/v1"}, false},
		{Config{UseResponses: true, BaseURL: "https://api.openai.com/v1"}, true},
		{Config{UseResponses: true, BaseURL: "https://api.openai.com.example/v1"}, false},
		{Config{BaseURL: "https://api.openai.com/v1"}, false},
	} {
		test.config.Model = "synthetic"
		m, err := New(test.config)
		if err != nil {
			t.Fatal(err)
		}
		if m.Capabilities("").AddedTools != test.want {
			t.Errorf("%+v 的判斷應為 %v", test.config, test.want)
		}
	}
}

// 不接受中途新增的協定直接列出全部工具，也不改動呼叫端的訊息。
func TestListedToolsKeepsTheRequest(t *testing.T) {
	request := addedToolsRequest()
	before, _ := json.Marshal(request)
	m := &Model{useResponses: true}
	copied := request
	copied.History = slices.Clone(request.History)
	m.prepareCodexUpdates(&copied, "synthetic")
	if len(copied.Tools) != 4 || copied.ThinkingMode != "high" || len(copied.History[3].AddedTools()) != 0 {
		t.Errorf("工具 %d 個、程度 %s", len(copied.Tools), copied.ThinkingMode)
	}
	if after, _ := json.Marshal(request); string(after) != string(before) {
		t.Error("改動了呼叫端的請求")
	}
}
