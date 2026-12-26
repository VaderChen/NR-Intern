package openaicompat

import (
	"bytes"
	"reflect"
	"slices"
)

// 以下判斷兩個項目的編碼是否相同。每一步都會比較整份歷史，而內容多半是同一份字串，逐欄比較只需核對指標；
// reflect.DeepEqual 在長對話中占去可觀的運算。漏比欄位會送出舊內容，因此新增欄位時必須一併加入，
// TestSameItemsCompareEveryField 會檢查。

// sameChatMessage 不比較只供轉接層使用、不影響編碼的 Continuation 與 harnessNote。
func sameChatMessage(left, right *chatMessage) bool {
	return left.Role == right.Role && left.ToolCallID == right.ToolCallID && sameContent(left.Content, right.Content) &&
		left.Refusal == right.Refusal && left.ReasoningContent == right.ReasoningContent && left.Reasoning == right.Reasoning &&
		left.thinkingMode == right.thinkingMode && left.cacheBoundary == right.cacheBoundary && slices.Equal(left.addedTools, right.addedTools) &&
		slices.Equal(left.images, right.images) && slices.EqualFunc(left.ToolCalls, right.ToolCalls, sameToolCall)
}

func sameToolCall(left, right toolCall) bool {
	return left.Index == right.Index && left.ID == right.ID && left.Type == right.Type &&
		left.Function.Name == right.Function.Name && left.Function.Arguments == right.Function.Arguments &&
		sameBytes(left.Function.raw, right.Function.raw)
}

func sameClaudeMessage(left, right *claudeMessage) bool {
	// 沒有省略空值，nil 與空陣列的編碼不同。
	return left.Role == right.Role && samePointer(left.OutputConfig, right.OutputConfig) && (left.Content == nil) == (right.Content == nil) &&
		slices.EqualFunc(left.Content, right.Content, sameClaudeBlock)
}

func sameClaudeBlock(left, right claudeBlock) bool {
	return left.Type == right.Type && left.Text == right.Text && left.ID == right.ID && left.Name == right.Name &&
		left.ToolUseID == right.ToolUseID && sameBytes(left.Citations, right.Citations) && sameBytes(left.Caller, right.Caller) && left.Signature == right.Signature && left.Data == right.Data &&
		samePointer(left.Thinking, right.Thinking) && samePointer(left.CacheControl, right.CacheControl) &&
		samePointer(left.Tool, right.Tool) && samePointer(left.Source, right.Source) && left.Title == right.Title && sameBytes(left.Input, right.Input) && sameContent(left.Content, right.Content) &&
		(left.referenced == nil && right.referenced == nil || reflect.DeepEqual(left.referenced, right.referenced))
}

func sameCodexItem(left, right *codexInputItem) bool {
	return left.Type == right.Type && left.Role == right.Role && left.CallID == right.CallID && left.Name == right.Name &&
		left.Arguments == right.Arguments && left.cacheBoundary == right.cacheBoundary && sameBytes(left.Raw, right.Raw) &&
		samePointer(left.Output, right.Output) && samePointer(left.Reasoning, right.Reasoning) && slices.Equal(left.Tools, right.Tools) &&
		slices.EqualFunc(left.Content, right.Content, sameCodexPart)
}

func sameCodexPart(left, right codexContentPart) bool {
	return left.Type == right.Type && left.Text == right.Text && left.Refusal == right.Refusal &&
		left.ImageURL == right.ImageURL && left.Filename == right.Filename && left.FileData == right.FileData && samePointer(left.CacheBreakpoint, right.CacheBreakpoint)
}

func sameContent(left, right any) bool {
	if text, found := left.(string); found {
		other, found := right.(string)
		return found && text == other
	}
	return left == nil && right == nil || reflect.DeepEqual(left, right)
}

func samePointer[T comparable](left, right *T) bool {
	return left == right || left != nil && right != nil && *left == *right
}

func sameBytes(left, right []byte) bool {
	return len(left) == len(right) && (len(left) == 0 || &left[0] == &right[0] || bytes.Equal(left, right))
}
