package domain

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
)

func visited(value any) (string, bool) {
	var text strings.Builder
	visit := func(part string) { text.WriteString(part) }
	ok := visitJSON(value, visit, func(part string) { VisitJSONString(part, visit) })
	return text.String(), ok
}

// sameCharacters 忽略跳脫後的實際數字與欄位次序，只比較計數會用到的字元種類。
func sameCharacters(t *testing.T, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	got, ok := visited(value)
	if ok != (err == nil) {
		t.Fatalf("可編碼的判斷不同：%v，%v", ok, err)
	}
	if err != nil {
		return
	}
	normalize := func(text string) string {
		runes := []rune(text)
		for index, char := range runes {
			if char < 0x7F {
				runes[index] = 'a'
			}
		}
		slices.Sort(runes)
		return string(runes)
	}
	if normalize(got) != normalize(string(encoded)) {
		t.Fatalf("計數內容不同\n得到 %q\n預期 %q", got, encoded)
	}
}

func TestToolArgumentsMatchMarshal(t *testing.T) {
	for _, value := range []any{
		nil, true, false, "", "一般文字 plain", "引號\" 反斜線\\ 換行\n\r\t\b\f\x01\x7f", "<a>&", "\u2028\u2029", "壞\xff字\xe4\xb8", "😀",
		0.0, 1.0, -12.0, 1.5, 1e15, 1e21, 1e-7, 123456789012.0, math.Copysign(0, -1), math.NaN(), math.Inf(1),
		json.Number("12.50"), 7, int64(8), []string{"甲", "乙"}, map[string]string{"k": "<v>"},
		[]any(nil), []any{}, map[string]any(nil), map[string]any{},
		map[string]any{"路徑": "a\\b", "edits": []any{map[string]any{"old": "x\n", "new": "<y>", "n": 3.0}, nil, true}, "z": math.Pi},
		map[string]any{"bad": math.NaN()}, []any{func() {}},
	} {
		sameCharacters(t, value)
	}
}

func FuzzToolArguments(f *testing.F) {
	f.Add(`{"a":["中\n<",1.25,-3e40],"b":{"c":null}}`)
	f.Add("\"\\u2028\xff\"")
	f.Fuzz(func(t *testing.T, text string) {
		sameCharacters(t, map[string]any{text: text})
		var value any
		if json.Unmarshal([]byte(text), &value) == nil {
			sameCharacters(t, value)
		}
	})
}

// 對話紀錄讀回後要能還原當初的參數，數字的寫法也不例外。
func TestToolCallKeepsNumberSpelling(t *testing.T) {
	const encoded = `{"id":"c","name":"tool","arguments":{"id":1234567890123456789,"list":[{"id":9007199254740993}],"price":1.10,"size":5.0}}`
	var call ToolCall
	if err := json.Unmarshal([]byte(encoded), &call); err != nil {
		t.Fatal(err)
	}
	if again, err := json.Marshal(call); err != nil || string(again) != encoded {
		t.Fatalf("%s（%v）", again, err)
	}
	if err := json.Unmarshal([]byte(`{"id":"c","arguments":[1]}`), &call); err == nil {
		t.Fatal("參數不是物件時應回報錯誤")
	}
}
