package openaicompat

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"AgenticService/src/domain"
)

// 其他模型留下的重複或不合法的呼叫 ID，送往 Claude 時要轉成可接受的形式；呼叫與結果仍要配對，後續請求也要維持相同開頭。
func TestClaudeToolIDsAreUniqueAndValid(t *testing.T) {
	ids := []string{"call_0", "functions.lookup:1", "call_0", "toolu_ok", "functions.lookup:1", "call_0"}
	var history []domain.Message
	var previous []map[string]any
	for turn, id := range ids {
		history = append(history,
			domain.Message{Role: "assistant", ToolCalls: []domain.ToolCall{{ID: id, Name: "lookup", Arguments: map[string]any{"turn": turn}}, {ID: fmt.Sprint("extra-", turn), Name: "lookup"}}},
			domain.Message{Role: "tool", ToolCallID: id, ToolName: "lookup", Content: fmt.Sprint("結果 ", turn)},
			domain.Message{Role: "tool", ToolCallID: fmt.Sprint("extra-", turn), ToolName: "lookup", Content: fmt.Sprint("其他 ", turn)})
		_, payload := claudeCacheRequest(t, domain.ModelRequest{History: append([]domain.Message{{Role: "user", Content: "查詢"}}, history...), Tools: claudeCacheTools()})
		// 去掉每次都會移動的快取斷點後，先前的訊息必須逐字相同。
		for _, message := range payload.Messages {
			for _, block := range message["content"].([]any) {
				delete(block.(map[string]any), "cache_control")
			}
		}
		if len(previous) > 0 && !reflect.DeepEqual(previous, payload.Messages[:len(previous)]) {
			t.Fatalf("第 %d 輪改變了先前的訊息", turn)
		}
		previous = payload.Messages
	}
	var calls []string
	for index, message := range previous {
		if message["role"] != "assistant" {
			continue
		}
		uses, results := message["content"].([]any), previous[index+1]["content"].([]any)
		for position, use := range uses {
			id := use.(map[string]any)["id"].(string)
			if !validClaudeToolID(id) || results[position].(map[string]any)["tool_use_id"] != id {
				encoded, _ := json.Marshal([]any{message, previous[index+1]})
				t.Fatalf("呼叫與結果沒有配對：%s", encoded)
			}
			calls = append(calls, id)
		}
	}
	seen := map[string]bool{}
	for _, id := range calls {
		if seen[id] {
			t.Fatalf("ID %q 重複", id)
		}
		seen[id] = true
	}
	// 合法且第一次出現的 ID 原樣保留。
	if len(calls) != 2*len(ids) || calls[0] != "call_0" || calls[6] != "toolu_ok" {
		t.Fatalf("轉換後的 ID = %v", calls)
	}
}
