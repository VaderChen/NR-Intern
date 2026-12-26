package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// 緩衝區在事件之間重複使用：已交出的文字、工具參數與思考簽章不可被後面的事件覆寫，
// 超過初始緩衝區的長行也要完整。
func TestStreamBufferReuseKeepsEarlierContent(t *testing.T) {
	long := strings.Repeat("長內容", 20_000)
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	pieces := []string{"第一段", long, "x", "最後一段"}
	want := strings.Join(pieces, "")
	collect := func(deltas *[]string) func(domain.ModelEvent) error {
		return func(event domain.ModelEvent) error {
			if event.Type == domain.ModelEventTextDelta {
				*deltas = append(*deltas, event.Delta)
			}
			return nil
		}
	}
	check := func(t *testing.T, response domain.ModelResponse, deltas []string, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if response.Content != want || strings.Join(deltas, "") != want {
			t.Fatalf("內容 %d 字、事件 %d 字，應為 %d 字", len(response.Content), len(strings.Join(deltas, "")), len(want))
		}
		if len(response.ToolCalls) != 1 || response.ToolCalls[0].Arguments["path"] != long {
			t.Fatal("工具參數遭覆寫或截斷")
		}
	}
	arguments := encode(map[string]string{"path": long})

	t.Run("chat", func(t *testing.T) {
		var body strings.Builder
		for _, piece := range pieces {
			// 一個事件分成多個 data 欄位時，以換行相接後仍須是合法 JSON。
			fmt.Fprintf(&body, ": keep-alive\r\ndata: {\"choices\":[{\"delta\":\r\ndata: %s\r\ndata:}]}\r\n\r\n", encode(map[string]string{"content": piece}))
		}
		fmt.Fprintf(&body, "data: %s\n\ndata: [DONE]\n\n", encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "delta": map[string]any{
			"tool_calls": []any{map[string]any{"index": 0, "id": "c", "function": map[string]string{"name": "file_read", "arguments": arguments}}}}}}}))
		var deltas []string
		response, err := decodeStream(strings.NewReader(body.String()), "m", "", "", collect(&deltas))
		check(t, response, deltas, err)
	})

	t.Run("claude", func(t *testing.T) {
		var body strings.Builder
		send := func(value any) { fmt.Fprintf(&body, "event: x\ndata: %s\n\n", encode(value)) }
		send(map[string]any{"type": "message_start", "message": map[string]any{"id": "m"}})
		send(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "thinking", "thinking": ""}})
		send(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "signature_delta", "signature": "簽章"}})
		send(map[string]any{"type": "content_block_stop", "index": 0})
		send(map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "text", "text": ""}})
		for _, piece := range pieces {
			send(map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "text_delta", "text": piece}})
		}
		send(map[string]any{"type": "content_block_stop", "index": 1})
		send(map[string]any{"type": "content_block_start", "index": 2, "content_block": map[string]any{"type": "tool_use", "id": "c", "name": "file_read", "input": map[string]any{}}})
		send(map[string]any{"type": "content_block_delta", "index": 2, "delta": map[string]any{"type": "input_json_delta", "partial_json": arguments}})
		send(map[string]any{"type": "content_block_stop", "index": 2})
		send(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}})
		send(map[string]any{"type": "message_stop"})
		var deltas []string
		response, _, err := decodeReply(strings.NewReader(body.String()), true, false, "m", "", collect(&deltas))
		check(t, response, deltas, err)
		if response.Continuation == nil || !strings.Contains(string(response.Continuation.Items[0]), "簽章") {
			t.Fatal("思考簽章遭覆寫")
		}
	})

	t.Run("responses", func(t *testing.T) {
		var body strings.Builder
		send := func(value map[string]any) {
			fmt.Fprintf(&body, "event: %s\ndata: %s\n\n", value["type"], encode(value))
		}
		for _, piece := range pieces {
			send(map[string]any{"type": "response.output_text.delta", "delta": piece})
		}
		send(map[string]any{"type": "response.output_item.done", "output_index": 1, "item": map[string]any{"type": "function_call", "id": "i", "call_id": "c", "name": "file_read", "arguments": arguments}})
		send(map[string]any{"type": "response.completed", "response": map[string]any{"id": "r"}})
		var deltas []string
		response, err := decodeCodexStream(strings.NewReader(body.String()), "m", "", "", collect(&deltas))
		check(t, response, deltas, err)
	})
}
