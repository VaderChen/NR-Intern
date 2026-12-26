package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"reflect"
	"slices"
)

// encodedCalls 是一則 assistant 訊息的工具呼叫，以及參數已編碼的結果；建立後不可修改。
type encodedCalls struct {
	source  []domain.ToolCall
	encoded []toolCall
}

// callEncoder 依序編碼歷史中的工具呼叫。歷史只追加，而每一步都重新編碼所有參數，
// 長任務有大半的配置都花在這裡；因此沿用上一步相同位置且內容相同的結果。
// 參數在各步之間是同一份 map，比較時多半只需核對指標。nil 代表不沿用。
type callEncoder struct {
	previous, current []encodedCalls
	// raw 代表把參數保留為 JSON 位元組，供 Claude 直接放進訊息，不另外產生字串。
	raw bool
}

func (e *callEncoder) encode(calls []domain.ToolCall) []toolCall {
	if len(calls) == 0 {
		return []toolCall{}
	}
	if e == nil {
		return encodeToolCalls(calls, false)
	}
	index := len(e.current)
	if index < len(e.previous) && slices.EqualFunc(e.previous[index].source, calls, sameCall) {
		e.current = append(e.current, e.previous[index])
		return e.previous[index].encoded
	}
	// 呼叫端可能重用同一個陣列，因此保留複本。
	value := encodedCalls{source: slices.Clone(calls), encoded: encodeToolCalls(calls, e.raw)}
	e.current = append(e.current, value)
	return value.encoded
}

// restart 在同一步要重新組出請求時，從頭依序編碼。
func (e *callEncoder) restart() {
	if len(e.current) > 0 {
		e.previous, e.current = e.current, nil
	}
}

// sameCall 只比較會送出的欄位，必須與 encodeToolCalls 一致。
func sameCall(left, right domain.ToolCall) bool {
	return left.ID == right.ID && left.Name == right.Name && reflect.DeepEqual(left.Arguments, right.Arguments)
}

func encodeToolCalls(calls []domain.ToolCall, raw bool) []toolCall {
	result := make([]toolCall, 0, len(calls))
	for _, call := range calls {
		arguments := []byte("{}")
		// 沒有參數的呼叫在對話紀錄裡省略 arguments，讀回後是 nil。協定要求參數是物件，
		// 送出 null 會讓下一步的請求不合規格。
		if call.Arguments != nil {
			arguments, _ = json.Marshal(call.Arguments)
		}
		function := functionCall{Name: call.Name}
		if raw {
			function.raw = arguments
		} else {
			function.Arguments = string(arguments)
		}
		result = append(result, toolCall{ID: call.ID, Type: "function", Function: function})
	}
	return result
}
