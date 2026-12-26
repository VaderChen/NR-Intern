package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// 轉接層可以保留收到的請求，因此之後的步驟不可改寫先前請求的歷史，不論當時有沒有註記。
func TestSentHistoryIsNotOverwritten(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	var requests []domain.ModelRequest
	var sent [][]domain.Message
	model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
		requests, sent = append(requests, request), append(sent, slices.Clone(request.History))
		if len(requests) > 12 {
			return domain.ModelResponse{Content: "完成"}, nil
		}
		id := fmt.Sprintf("call_%d", len(requests))
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: "file_read", Arguments: map[string]any{"path": id}}}}, nil
	}}
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: strings.Repeat("資料", 900)}, nil
	}}
	runner := &Runner{Model: model, Tools: tools, Sessions: sessions, ToolCallMode: ToolCallModeNative, SystemPrompt: "system"}
	runner.Context = &ContextManager{Model: model, Sessions: sessions, Logger: logging.Discard(), Config: ContextConfig{MaxHistoryCharacters: 9_000}}
	for run := range 2 {
		if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: "讀取所有檔案"}, nil); err != nil {
			t.Fatal(err)
		}
		if run == 0 {
			requests, sent = requests[:0:0], sent[:0:0]
		}
	}
	if len(requests) < 12 {
		t.Fatalf("只有 %d 次請求", len(requests))
	}
	for index := range requests {
		if !reflect.DeepEqual(requests[index].History, sent[index]) {
			t.Errorf("第 %d 次請求的歷史在送出後改變", index+1)
		}
	}
	// 沒有註記時也不可直接交出原本的 slice。
	history := []domain.Message{{ID: "a"}, {ID: "b"}}
	woven := (&runNotes{}).weave(history)
	history[0].ID = "c"
	if len(woven) != 2 || woven[0].ID != "a" {
		t.Errorf("weave 沒有複製：%v", woven)
	}
}

// 緩衝重複使用同一塊記憶體；變短時清掉多出來的舊內容。
func TestWindowBufferIsReusedWithinARun(t *testing.T) {
	manager := &ContextManager{}
	build := func(ctx context.Context, count int) []domain.Message {
		messages := make([]sequencedMessage, count)
		for index := range messages {
			messages[index].Message = domain.Message{ID: fmt.Sprint(count, "/", index)}
		}
		result := manager.windowMessages(ctx, messages)
		if !reflect.DeepEqual(result, sequencedToMessages(messages)) {
			t.Fatalf("%d 則的內容不同", count)
		}
		return result
	}
	ctx := withReusedWindow(context.Background())
	first := build(ctx, 40)
	if second := build(ctx, 42); &first[0] != &second[0] {
		t.Error("稍微變長時應沿用同一塊記憶體")
	}
	if shorter := build(ctx, 3); &first[0] != &shorter[0] || first[3].ID != "" || first[39].ID != "" {
		t.Error("變短時應沿用並清掉舊內容")
	}
	if grown := build(ctx, 500); len(grown) != 500 {
		t.Error("變長時應重新配置")
	}
	if left, right := build(context.Background(), 2), build(context.Background(), 2); &left[0] == &right[0] {
		t.Error("Run 以外不可共用")
	}
}
