package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type claudeCachePayload struct {
	System   []map[string]any `json:"system"`
	Tools    []map[string]any `json:"tools"`
	Messages []map[string]any `json:"messages"`
}

func claudeCacheRequest(t *testing.T, request domain.ModelRequest) ([]byte, claudeCachePayload) {
	t.Helper()
	m, err := New(Config{UseClaude: true, BaseURL: "https://example.invalid/v1", Model: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := m.claudeRequest(request, "synthetic", true)
	if err != nil {
		t.Fatal(err)
	}
	var payload claudeCachePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	return body, payload
}

func claudeCacheTools() []domain.ToolDefinition {
	schema := map[string]any{"type": "object", "properties": map[string]any{}}
	return []domain.ToolDefinition{
		{Name: "lookup", Description: "查詢", InputSchema: schema},
		{Name: "write", Description: "寫入", InputSchema: schema},
	}
}

func TestClaudeCacheBreakpointsSmoke(t *testing.T) {
	request := domain.ModelRequest{
		SystemPrompt: "固定系統", HostPrompt: "主機環境", ToolPrompt: "工具說明", PhasePrompt: "階段規則",
		ContextPrompt: "記憶", Tools: claudeCacheTools(), UserPrompt: "查詢",
	}
	_, payload := claudeCacheRequest(t, request)
	want := map[string]any{"type": "ephemeral"}
	if len(payload.Tools) != 2 || len(payload.System) != 4 {
		t.Fatalf("tools=%d system=%d", len(payload.Tools), len(payload.System))
	}
	if _, marked := payload.Tools[0]["cache_control"]; marked {
		t.Fatal("只應標記最後一個工具定義")
	}
	if !reflect.DeepEqual(payload.Tools[1]["cache_control"], want) {
		t.Fatalf("最後一個工具定義未標記：%v", payload.Tools[1])
	}
	for index, block := range payload.System {
		_, marked := block["cache_control"]
		if marked != (index == 3) {
			t.Fatalf("system[%d] 的快取標記不正確：%v", index, block)
		}
	}
	if !reflect.DeepEqual(payload.System[3]["cache_control"], want) {
		t.Fatalf("固定指示的結尾未標記：%v", payload.System[3])
	}
	if got := claudeMarkedTexts(payload.Messages); !reflect.DeepEqual(got, []string{"查詢"}) {
		t.Fatalf("對話只應標記最後一個區塊：%v", got)
	}
	if len(request.Tools[1].InputSchema) != 2 {
		t.Fatal("污染呼叫端的工具定義")
	}
}

func TestClaudeCacheBreakpointEdgesSmoke(t *testing.T) {
	_, onlySystem := claudeCacheRequest(t, domain.ModelRequest{SystemPrompt: "固定系統", PhasePrompt: "階段", UserPrompt: "你好"})
	if len(onlySystem.Tools) != 0 || len(onlySystem.System) != 2 {
		t.Fatalf("tools=%d system=%d", len(onlySystem.Tools), len(onlySystem.System))
	}
	if _, marked := onlySystem.System[0]["cache_control"]; marked {
		t.Fatal("只需標記最後一段固定指示")
	}
	if _, marked := onlySystem.System[1]["cache_control"]; !marked {
		t.Fatal("固定指示的結尾未標記")
	}
	_, bare := claudeCacheRequest(t, domain.ModelRequest{UserPrompt: "你好"})
	if len(bare.System) != 0 || !reflect.DeepEqual(claudeMarkedTexts(bare.Messages), []string{"你好"}) {
		t.Fatalf("只有對話時應標記尾端：%v", bare.Messages)
	}
}

func claudeMarkedTexts(messages []map[string]any) []string {
	var result []string
	for _, message := range messages {
		for _, value := range message["content"].([]any) {
			block := value.(map[string]any)
			if _, marked := block["cache_control"]; !marked {
				continue
			}
			text, _ := block["text"].(string)
			if text == "" {
				text, _ = block["content"].(string)
			}
			result = append(result, text)
		}
	}
	return result
}

// 對話最多兩個斷點：尾端供下一輪讀取，目前使用者要求之前供下一個 Run 讀取。
// 附在使用者要求前面的註記不會帶到下一個 Run，因此斷點必須排在註記之前。
func TestClaudeCacheMarksRunBoundarySmoke(t *testing.T) {
	note := domain.Message{Role: "user", Content: "註記", Metadata: map[string]any{"phase": domain.MessagePhaseHarnessNote}}
	call := domain.Message{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: "call", Name: "lookup", Arguments: map[string]any{}}}}
	_, payload := claudeCacheRequest(t, domain.ModelRequest{
		SystemPrompt: "固定系統", ContextPrompt: "範圍", Tools: claudeCacheTools(),
		History: []domain.Message{
			{Role: "user", Content: "第一題"}, {Role: "assistant", Content: "第一題的回答"},
			note, {Role: "user", Content: "第二題"}, call, {Role: "tool", ToolCallID: "call", Content: "工具結果"}, note,
		},
	})
	if got := claudeMarkedTexts(payload.Messages); !reflect.DeepEqual(got, []string{"第一題的回答", "註記"}) {
		t.Fatalf("斷點位置不正確：%v", got)
	}
}

// 斷點不是內容：思考簽章綁定的前綴摘要必須與沒有斷點時相同，
// 加入快取之前保存的摘要才不會全部失效。
func TestClaudeCacheKeepsPrefixHashSmoke(t *testing.T) {
	body, _ := claudeCacheRequest(t, domain.ModelRequest{
		SystemPrompt: "固定系統", HostPrompt: "主機環境", PhasePrompt: "階段", Tools: claudeCacheTools(), UserPrompt: "查詢",
	})
	var generic map[string]any
	if err := json.Unmarshal(body, &generic); err != nil {
		t.Fatal(err)
	}
	removed := 0
	blocks := append(append([]any{}, generic["system"].([]any)...), generic["tools"].([]any)...)
	for _, message := range generic["messages"].([]any) {
		blocks = append(blocks, message.(map[string]any)["content"].([]any)...)
	}
	for _, item := range blocks {
		if _, marked := item.(map[string]any)["cache_control"]; marked {
			delete(item.(map[string]any), "cache_control")
			removed++
		}
	}
	if removed != 3 {
		t.Fatalf("預期三個斷點，實際 %d", removed)
	}
	plain, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	marked, err := claudeRequestPrefixHash(body)
	if err != nil {
		t.Fatal(err)
	}
	unmarked, err := claudeRequestPrefixHash(plain)
	if err != nil {
		t.Fatal(err)
	}
	if marked != unmarked {
		t.Fatal("快取斷點改變了前綴摘要")
	}
}

// 逐則累加的摘要必須與整份編碼的結果相同，否則已保存的思考狀態會全部失效。
func TestClaudeIncrementalPrefixHashMatchesReferenceSmoke(t *testing.T) {
	m, err := New(Config{UseClaude: true, BaseURL: "https://example.invalid/v1", Model: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	history := []domain.Message{}
	for index := range 6 {
		id := string(rune('a' + index))
		request := domain.ModelRequest{SystemPrompt: "固定 <系統> & 提示", PhasePrompt: "階段", Tools: claudeCacheTools(), History: history, UserPrompt: "問題" + id}
		encoded, hash, _, err := m.encodeClaudeRequest(request, m.messages(request, nil), "synthetic", true, encodedItems[claudeMessage]{})
		if err != nil {
			t.Fatal(err)
		}
		body, err := bodyBytes(encoded, nil, err)
		if err != nil {
			t.Fatal(err)
		}
		if want, err := claudeRequestPrefixHash(body); err != nil || hash != want {
			t.Fatalf("第 %d 次請求的摘要不同：%s != %s (%v)", index, hash, want, err)
		}
		thinking := json.RawMessage(`{"type":"thinking","thinking":"","signature":"signature-` + id + `"}`)
		history = append(history,
			domain.Message{Role: "user", Content: "問題" + id},
			domain.Message{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: id, Name: "lookup", Arguments: map[string]any{"q": 1.5, "html": "<b>"}}},
				Continuation: &domain.ModelContinuation{Protocol: "claude-messages", Scope: m.continuationScope, Model: "synthetic", PrefixHash: hash, Items: []json.RawMessage{thinking}}},
			domain.Message{Role: "tool", ToolCallID: id, Content: "結果"})
	}
	body, err := m.claudeRequest(domain.ModelRequest{SystemPrompt: "固定 <系統> & 提示", PhasePrompt: "階段", Tools: claudeCacheTools(), History: history}, "synthetic", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(body), `"signature":"signature-`); got != 6 {
		t.Fatalf("保留的思考區塊 %d 個，預期 6", got)
	}
}
