package openaicompat

import (
	"AgenticService/src/domain"
	"slices"
	"testing"
)

func TestCallEncoderReusesOnlyIdenticalCalls(t *testing.T) {
	call := func(id, name, value string) []domain.ToolCall {
		return []domain.ToolCall{{ID: id, Name: name, Arguments: map[string]any{"path": value}}}
	}
	history := [][]domain.ToolCall{call("c1", "read", "a"), call("c1", "read", "b"), call("c3", "read", "c")}
	first := callEncoder{raw: true}
	for _, calls := range history {
		first.encode(calls)
	}
	first.restart()

	// 有些上游每一輪都使用相同的呼叫 ID，因此不能只看 ID。
	changed := slices.Clone(history)
	changed[1] = call("c1", "read", "改過")
	for index, calls := range changed {
		got := first.encode(calls)
		reused := &got[0] == &first.previous[index].encoded[0]
		if want := index != 1; reused != want {
			t.Errorf("第 %d 則沿用 = %v，應為 %v", index+1, reused, want)
		}
	}
	if got := string(first.current[1].encoded[0].Function.raw); got != `{"path":"改過"}` {
		t.Fatalf("送出了舊的參數：%s", got)
	}
	first.restart()
	for index, calls := range [][]domain.ToolCall{call("c9", "read", "a"), call("c1", "write", "改過"), history[2], history[0]} {
		if got := first.encode(calls)[0]; got.ID != calls[0].ID || got.Function.Name != calls[0].Name {
			t.Errorf("第 %d 則沿用了不同的呼叫：%+v", index+1, got)
		}
	}

	// 呼叫端重用並改寫同一個陣列時，不可把改寫後的內容誤認為先前已編碼的內容。
	shared := call("c1", "read", "a")
	aliased := callEncoder{}
	aliased.encode(shared)
	aliased.restart()
	shared[0].Name = "write"
	if got := aliased.encode(shared)[0].Function.Name; got != "write" {
		t.Fatalf("沿用了改寫前的名稱：%s", got)
	}
}
