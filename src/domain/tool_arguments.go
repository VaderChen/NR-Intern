package domain

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"unicode/utf8"
)

// UnmarshalJSON 保留參數裡數字的原始寫法，與模型回應的解碼方式一致。
//
// 每一步的歷史都從對話紀錄讀回。用 float64 解碼時，超過 2^53 的 ID 會變成另一個數字，
// 模型接著看到、並可能再拿去呼叫工具的，就不是它原本查到的那一筆。
func (c *ToolCall) UnmarshalJSON(data []byte) error {
	type plain ToolCall
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode((*plain)(c))
}

// VisitArguments 依序傳入參數經 json.Marshal 後的文字片段，但不組出整份 JSON。只供計算字數與
// token：物件欄位的次序與實際輸出不同。無法編碼時回傳 false，已傳入的片段應捨棄。
//
// 字串與欄位名稱以原文傳給 visitString，由呼叫端以 VisitJSONString 取得跳脫後的內容，或沿用先前的計數。
//
// 整段歷史的工具參數每一步都要重新計算，而內容多半是 JSON 解碼後的基本型別；其餘型別交給 json.Marshal。
func (c ToolCall) VisitArguments(visit, visitString func(string)) bool {
	return visitJSON(c.Arguments, visit, visitString)
}

func visitJSON(value any, visit, visitString func(string)) bool {
	switch value := value.(type) {
	case nil:
		visit("null")
	case bool:
		visit(strconv.FormatBool(value))
	case string:
		visitString(value)
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return false
		}
		if value != math.Trunc(value) || math.Abs(value) >= 1e15 || (value == 0 && math.Signbit(value)) {
			return visitMarshaled(value, visit)
		}
		var digits [20]byte
		visit(string(strconv.AppendInt(digits[:0], int64(value), 10)))
	case []any:
		if value == nil {
			visit("null")
			return true
		}
		visit("[")
		for index, item := range value {
			if index > 0 {
				visit(",")
			}
			if !visitJSON(item, visit, visitString) {
				return false
			}
		}
		visit("]")
	case map[string]any:
		if value == nil {
			visit("null")
			return true
		}
		visit("{")
		first := true
		for key, item := range value {
			if !first {
				visit(",")
			}
			first = false
			visitString(key)
			visit(":")
			if !visitJSON(item, visit, visitString) {
				return false
			}
		}
		visit("}")
	default:
		return visitMarshaled(value, visit)
	}
	return true
}

func visitMarshaled(value any, visit func(string)) bool {
	encoded, err := json.Marshal(value)
	if err == nil {
		visit(string(encoded))
	}
	return err == nil
}

// VisitJSONString 依序傳入字串經 json.Marshal 後的片段，含引號。跳脫規則與 encoding/json 相同，
// 包含 HTML 字元與 U+2028、U+2029；跳脫字元的數字與實際輸出不同，只供計數。
func VisitJSONString(value string, visit func(string)) {
	const long = `\u0000`
	visit(`"`)
	start := 0
	for index := 0; index < len(value); {
		size, escaped := 1, ""
		switch char := value[index]; {
		case char == '"', char == '\\', char == '\n', char == '\r', char == '\t', char == '\b', char == '\f':
			escaped = long[:2]
		case char < ' ', char == '<', char == '>', char == '&':
			escaped = long
		case char >= utf8.RuneSelf:
			var decoded rune
			decoded, size = utf8.DecodeRuneInString(value[index:])
			if decoded == '\u2028' || decoded == '\u2029' {
				escaped = long
			} else if decoded == utf8.RuneError && size == 1 {
				escaped = invalidText
			}
		}
		if escaped != "" {
			if start < index {
				visit(value[start:index])
			}
			visit(escaped)
			start = index + size
		}
		index += size
	}
	if start < len(value) {
		visit(value[start:])
	}
	visit(`"`)
}

// invalidText 是 encoding/json 取代無效 UTF-8 的內容，直接取自目前的實作。
var invalidText = func() string {
	encoded, _ := json.Marshal("\xff")
	return string(encoded[1 : len(encoded)-1])
}()
