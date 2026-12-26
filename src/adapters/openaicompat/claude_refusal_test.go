package openaicompat

import (
	"strings"
	"testing"

	"AgenticService/src/domain"
)

// 拒答可能在輸出前或輸出途中發生；兩種都不得採用片段，並保留供應商的說明。
func TestClaudeRefusalKeepsOnlyTheExplanation(t *testing.T) {
	details := `"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"declined"}`
	text := []string{`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"寫到一半"}}`, `{"type":"content_block_stop","index":0}`}
	tool := []string{`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"write","input":{}}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`, `{"type":"content_block_stop","index":0}`}
	stream := func(blocks []string, delta string) string {
		events := append([]string{`{"type":"message_start","message":{"usage":{"input_tokens":3}}}`}, blocks...)
		return claudeSmokeStream(append(events, `{"type":"message_delta","delta":{`+delta+`},"usage":{"output_tokens":4}}`, `{"type":"message_stop"}`)...)
	}
	named := domain.ModelRefusal{Category: "cyber", Explanation: "declined"}
	for _, tc := range []struct {
		name, body string
		streaming  bool
		want       domain.ModelRefusal
	}{
		{"輸出前", stream(nil, details), true, named},
		{"輸出途中", stream(text, details), true, named},
		{"完整工具之後", stream(tool, details), true, named},
		{"沒有分類", stream(nil, `"stop_reason":"refusal","stop_details":{"type":"refusal","category":null,"explanation":null}`), true, domain.ModelRefusal{}},
		{"沒有附帶說明", stream(nil, `"stop_reason":"refusal"`), true, domain.ModelRefusal{}},
		{"非串流", `{"type":"message","model":"m","content":[{"type":"text","text":"寫到一半"}],` + details + `,"usage":{"input_tokens":3,"output_tokens":4}}`, false, named},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, _, err := decodeReply(strings.NewReader(tc.body), tc.streaming, false, "m", "req", nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.StopReason != "refusal" || result.Refusal == nil || *result.Refusal != tc.want || result.Content != "" || result.ToolCalls != nil {
				t.Fatalf("result=%+v refusal=%+v", result, result.Refusal)
			}
		})
	}
}
