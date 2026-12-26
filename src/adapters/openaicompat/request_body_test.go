package openaicompat

import (
	"AgenticService/src/domain"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

// 內容刻意包含佔位字串、HTML 字元、行分隔符號與無效 UTF-8，且工具 schema 也有同名欄位。
func trickyTexts() []string {
	return []string{`"messages":[]`, `\"input\":[]`, "<a href=\"x\">&</a>\u2028", "壞字元\xff結尾", strings.Repeat("長內容🚀\n", 3_000), ""}
}

func trickyTools() []domain.ToolDefinition {
	return []domain.ToolDefinition{{Name: "tool", Description: `"messages":[]`, InputSchema: map[string]any{
		"type":       "object",
		"properties": map[string]any{"messages": []any{}, "input": []any{}, "zz": map[string]any{"messages": []any{}, "input": []any{}}},
	}}}
}

func trickyHistory() []domain.Message {
	var history []domain.Message
	for index, text := range trickyTexts() {
		id := fmt.Sprintf("call_%d", index)
		history = append(history,
			domain.Message{Role: "user", Content: "問題 " + text},
			domain.Message{Role: "assistant", Content: text, ToolCalls: []domain.ToolCall{{ID: id, Name: "tool", Arguments: map[string]any{"messages": text}}}},
			domain.Message{Role: "tool", ToolCallID: id, ToolName: "tool", Content: text},
			domain.Message{Role: "assistant", Content: "回答 " + text})
	}
	return history
}

func TestChatRequestBodyMatchesWholeEncoding(t *testing.T) {
	for _, text := range trickyTexts() {
		payload := chatRequest{Model: "m" + text, Messages: []chatMessage{}, Tools: []functionTool{{Type: "function", Function: functionDefinition{Name: "tool", Parameters: trickyTools()[0].InputSchema}}}, Stream: true}
		for count := range 4 {
			want, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			got, err := bodyBytes(payload.encode(encodedItems[chatMessage]{}))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%d 則訊息的本文不同：%v\n%.300s\n%.300s", count, err, got, want)
			}
			payload.Messages = append(payload.Messages, chatMessage{Role: "user", Content: text, ToolCalls: []toolCall{{ID: text}}})
		}
	}
}

func TestCodexRequestBodyMatchesWholeEncoding(t *testing.T) {
	request, err := buildCodexRequest(domain.ModelRequest{History: trickyHistory(), UserPrompt: "工作", Tools: trickyTools()}, "m", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Input = append(request.Input, codexInputItem{Raw: json.RawMessage(`{ "type": "reasoning", "encrypted_content": "<x>" }`)})
	// 未覆寫 Input 的整份編碼欄位順序不同，因此以相同的外層結構比較。
	want, err := json.Marshal(struct {
		codexRequest
		Input []codexInputItem `json:"input"`
	}{request, request.Input})
	if err != nil {
		t.Fatal(err)
	}
	got, err := bodyBytes(request.encode(encodedItems[codexInputItem]{}))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("本文不同：%v\n%.300s\n%.300s", err, got, want)
	}
}

func TestClaudeRequestBodyMatchesWholeEncoding(t *testing.T) {
	m, err := New(Config{UseClaude: true, BaseURL: "https://example.invalid/v1", APIKey: "synthetic", Model: "m", MaxOutputTokens: 4_096})
	if err != nil {
		t.Fatal(err)
	}
	history := trickyHistory()
	for end := 1; end <= len(history); end++ {
		request := domain.ModelRequest{SystemPrompt: `"messages":[]`, History: history[:end], Tools: trickyTools(), UserPrompt: "工作", ThinkingMode: "high"}
		// 第二輪起每則 assistant 都帶有思考續接狀態，逐則計算摘要時會沿用訊息的編碼。
		for index := range request.History {
			if request.History[index].Role != "assistant" {
				continue
			}
			prior := request
			prior.History = request.History[:index]
			prior.UserPrompt = ""
			_, hash, _, err := m.encodeClaudeRequest(prior, m.messages(prior, nil), "m", true, encodedItems[claudeMessage]{})
			if err != nil {
				t.Fatal(err)
			}
			request.History[index].Continuation = &domain.ModelContinuation{Protocol: "claude-messages", Scope: m.continuationScope, Model: "m", PrefixHash: hash,
				Items: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"<想>","signature":"s"}`)}}
		}
		got, err := m.claudeRequest(request, "m", true)
		if err != nil {
			t.Fatal(err)
		}
		// 解碼後整份重新編碼，欄位順序、跳脫與分隔必須完全相同。
		var whole struct {
			MaxTokens    int             `json:"max_tokens"`
			Messages     []claudeMessage `json:"messages"`
			Model        string          `json:"model"`
			OutputConfig json.RawMessage `json:"output_config"`
			Stream       bool            `json:"stream"`
			System       []claudeBlock   `json:"system"`
			ToolChoice   json.RawMessage `json:"tool_choice"`
			Tools        json.RawMessage `json:"tools"`
		}
		if err := json.Unmarshal(got, &whole); err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(whole)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%d 則歷史的本文不同：%v\n%.300s\n%.300s", end, err, got, want)
		}
		if marks := bytes.Count(got, []byte(`"cache_control":{"type":"ephemeral"}`)); marks < 3 || marks > 4 {
			t.Fatalf("快取斷點 %d 個", marks)
		}
	}
}

func BenchmarkClaudeRequestBody(b *testing.B) {
	m, _ := New(Config{UseClaude: true, BaseURL: "https://example.invalid/v1", APIKey: "synthetic", Model: "m"})
	request := domain.ModelRequest{SystemPrompt: "system", Tools: trickyTools(), UserPrompt: "工作"}
	for index := range 90 {
		id := fmt.Sprint("call_", index)
		request.History = append(request.History,
			domain.Message{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: id, Name: "tool", Arguments: map[string]any{"path": id}}},
				Continuation: &domain.ModelContinuation{Protocol: "claude-messages", Scope: m.continuationScope, Model: "m", PrefixHash: "x"}},
			domain.Message{Role: "tool", ToolCallID: id, Content: strings.Repeat("第 1 列 製令 WO-10001 狀態 running\n", 200)})
	}
	messages := m.messages(request, nil)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, _, err := m.encodeClaudeRequest(request, messages, "m", true, encodedItems[claudeMessage]{}); err != nil {
			b.Fatal(err)
		}
	}
}

// claudeRequest 讓測試只取得請求本文。
func (m *Model) claudeRequest(request domain.ModelRequest, model string, streaming bool) ([]byte, error) {
	body, _, _, err := m.encodeClaudeRequest(request, m.messages(request, nil), model, streaming, encodedItems[claudeMessage]{})
	return bodyBytes(body, err, err)
}

// bodyBytes 把分段的本文接成一份，供測試比對。
func bodyBytes(body *requestBody, _ any, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(body.reader())
	if err == nil && int64(len(data)) != body.size {
		err = fmt.Errorf("本文長度 %d 與宣告的 %d 不同", len(data), body.size)
	}
	return data, err
}
