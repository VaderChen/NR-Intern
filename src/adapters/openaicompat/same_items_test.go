package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"unsafe"
)

// checkFields 逐一改變 full 的每個欄位，確認比較結果不同；ignored 是不影響編碼的欄位。
// full 必須填滿所有欄位，因此新增欄位時這裡會先失敗。
func checkFields[T any](t *testing.T, full T, same func(left, right *T) bool, ignored ...string) {
	t.Helper()
	name := reflect.TypeFor[T]().Name()
	if copied := full; !same(&full, &copied) {
		t.Errorf("%s：相同的內容應視為相同", name)
	}
	for index := range reflect.TypeFor[T]().NumField() {
		field := reflect.TypeFor[T]().Field(index)
		changed := full
		value := reflect.ValueOf(&changed).Elem().Field(index)
		value = reflect.NewAt(field.Type, unsafe.Pointer(value.UnsafeAddr())).Elem() // 未匯出的欄位也要檢查。
		if value.IsZero() {
			t.Errorf("%s.%s：測試資料沒有填入這個欄位", name, field.Name)
			continue
		}
		value.SetZero()
		if want := slices.Contains(ignored, field.Name); same(&full, &changed) != want || same(&changed, &full) != want {
			t.Errorf("%s.%s：改變後的比較結果應為 %t", name, field.Name, want)
		}
	}
}

func values[T any](same func(left, right T) bool) func(left, right *T) bool {
	return func(left, right *T) bool { return same(*left, *right) }
}

func TestSameItemsCompareEveryField(t *testing.T) {
	text := "x"
	call := toolCall{Index: 1, ID: "c", Type: "function", Function: functionCall{Name: "n", Arguments: "{}", raw: json.RawMessage("{}")}}
	checkFields(t, call, values(sameToolCall))
	checkFields(t, call.Function, func(left, right *functionCall) bool {
		return sameToolCall(toolCall{Function: *left}, toolCall{Function: *right})
	})
	checkFields(t, chatMessage{Continuation: &domain.ModelContinuation{}, harnessNote: true, cacheBoundary: true, images: []domain.ImageRef{{ID: "i"}}, thinkingMode: "low", addedTools: []*domain.ToolDefinition{{Name: "x"}},
		Role: "user", Content: "x", Refusal: "x", ReasoningContent: "x", Reasoning: "x", ToolCalls: []toolCall{call}, ToolCallID: "c", paused: []claudeBlock{{}}}, sameChatMessage, "Continuation", "harnessNote", "paused")

	block := claudeBlock{Citations: json.RawMessage("[]"), Caller: json.RawMessage("{}"), Thinking: &text, Signature: "x", Data: "x", Type: "x", Text: "x", ID: "x", Name: "x", Input: json.RawMessage("{}"), ToolUseID: "x", Content: "x",
		Source: &claudeImageSource{Data: "x"}, Title: "x", Tool: &claudeAddedTool{&domain.ToolDefinition{Name: "x"}}, referenced: []map[string]any{{"name": "x"}}, CacheControl: &claudeCacheControl{Type: "x"}}
	checkFields(t, block, values(sameClaudeBlock))
	checkFields(t, claudeMessage{Role: "user", Content: []claudeBlock{block}, OutputConfig: &claudeOutputConfig{Effort: "low"}}, sameClaudeMessage)

	part := codexContentPart{Type: "x", Text: "x", Refusal: "x", ImageURL: "x", Filename: "x", FileData: "x", CacheBreakpoint: &cacheBreakpoint{Mode: "x"}}
	checkFields(t, part, values(sameCodexPart))
	checkFields(t, codexInputItem{Raw: json.RawMessage("{}"), cacheBoundary: true, Type: "x", Role: "x", Content: []codexContentPart{part}, CallID: "x", Name: "x", Arguments: "x", Output: &text,
		Tools: []codexAddedTool{{&domain.ToolDefinition{Name: "x"}}}, Reasoning: &codexEffort{Effort: "low"}}, sameCodexItem)

	// 內容相同、位置不同的值也要能沿用；型別或值不同則不可。
	other := "x"
	if !samePointer(&text, &other) || samePointer(&text, nil) || !sameBytes([]byte("ab"), []byte("ab")) || sameBytes([]byte("ab"), []byte("ac")) {
		t.Error("指標與位元組應比較內容")
	}
	parts := func(text string) any { return []chatContentPart{{Type: "text", Text: text}} }
	if !sameContent(parts("a"), parts("a")) || sameContent(parts("a"), parts("b")) || sameContent("a", parts("a")) || sameContent(parts("a"), "a") || sameContent("a", nil) || sameContent(nil, "") {
		t.Error("訊息內容應比較型別與值")
	}
	if left, right := (claudeMessage{Role: "user"}), (claudeMessage{Role: "user", Content: []claudeBlock{}}); sameClaudeMessage(&left, &right) {
		t.Error("null 與空陣列的編碼不同")
	}
}
