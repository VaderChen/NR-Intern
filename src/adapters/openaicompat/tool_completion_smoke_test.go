package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"strings"
	"testing"
)

func TestSmokeIncompleteToolArgumentsAcrossChatFormats(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, reason := range []string{"length", "tool_calls", "stop"} {
			t.Run(reason+map[bool]string{true: "/stream", false: "/json"}[stream], func(t *testing.T) {
				calls := []map[string]any{
					{"index": 0, "id": "first", "type": "function", "function": map[string]any{"name": "file_write", "arguments": `{"path":"first.txt","content":"ok"}`}},
					{"index": 1, "id": "incomplete", "type": "function", "function": map[string]any{"name": "file_write", "arguments": `{"path":"gomoku.html","content":"<html>`}},
				}
				var result domain.ModelResponse
				var err error
				if stream {
					// 工具參數分段抵達，終止原因在獨立封包。
					start, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": calls}}}})
					end, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": reason}}, "usage": map[string]any{"completion_tokens": 123}})
					result, err = decodeStream(strings.NewReader("data: "+string(start)+"\n\ndata: "+string(end)+"\n\ndata: [DONE]\n\n"), "m", "", "", nil)
				} else {
					body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"tool_calls": calls}, "finish_reason": reason}}, "usage": map[string]any{"completion_tokens": 123}})
					result, err = decodeJSONResponse(strings.NewReader(string(body)), "m", "", "", nil)
				}
				want := "tool_arguments_incomplete"
				if reason == "length" {
					want = "length"
				}
				if err != nil || result.StopReason != want || len(result.ToolCalls) != 0 || result.Usage.OutputTokens != 123 {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			})
		}
	}
}

func TestSmokeInvalidToolSyntaxIsNotTruncation(t *testing.T) {
	_, err := decodeToolCalls([]toolCall{{Function: functionCall{Name: "file_write", Arguments: `{"path":!}`}}})
	result := domain.ModelResponse{}
	if acceptCompleteToolCalls(&result, nil, err) == nil || result.StopReason != "" {
		t.Fatalf("語法錯誤不應視為缺尾：%v %+v", err, result)
	}
}

func TestSmokeResponsesIncompleteToolArguments(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{
		"id": "resp_test", "usage": map[string]any{"input_tokens": 10, "output_tokens": 20, "total_tokens": 30},
		"output": []any{map[string]any{"type": "function_call", "id": "item", "call_id": "call", "name": "file_write", "arguments": `{"content":"unfinished`}},
	}})
	result, err := decodeCodexStream(strings.NewReader("data: "+string(body)+"\n\n"), "m", "", "", nil)
	if err != nil || result.StopReason != "tool_arguments_incomplete" || len(result.ToolCalls) != 0 || result.Continuation != nil || result.Usage.OutputTokens != 20 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

// 相容服務可能在參數寫完前就宣告 tool_use；整批不執行，也不讓 Run 直接失敗。語法錯誤仍是錯誤。
func TestSmokeClaudeIncompleteToolArguments(t *testing.T) {
	for partial, incomplete := range map[string]bool{`{"path":"b.txt","content":"<html>`: true, `{"path":!}`: false} {
		var stream strings.Builder
		send := func(value map[string]any) {
			data, _ := json.Marshal(value)
			stream.WriteString("data: " + string(data) + "\n\n")
		}
		send(map[string]any{"type": "message_start", "message": map[string]any{"type": "message", "role": "assistant", "model": "m", "usage": map[string]any{"input_tokens": 10}}})
		for index, arguments := range []string{`{"path":"a.txt","content":"ok"}`, partial} {
			send(map[string]any{"type": "content_block_start", "index": index, "content_block": map[string]any{"type": "tool_use", "id": []string{"first", "second"}[index], "name": "file_write", "input": map[string]any{}}})
			send(map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]any{"type": "input_json_delta", "partial_json": arguments}})
			send(map[string]any{"type": "content_block_stop", "index": index})
		}
		send(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]any{"output_tokens": 20}})
		send(map[string]any{"type": "message_stop"})
		result, _, err := decodeReply(strings.NewReader(stream.String()), true, false, "m", "", nil)
		if !incomplete {
			if err == nil {
				t.Errorf("語法錯誤應回報：%+v", result)
			}
			continue
		}
		if err != nil || result.StopReason != "tool_arguments_incomplete" || len(result.ToolCalls) != 0 || result.Continuation != nil || result.Usage.OutputTokens != 20 {
			t.Errorf("result=%+v err=%v", result, err)
		}
	}
}
