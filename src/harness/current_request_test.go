package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"fmt"
	"strings"
	"testing"
)

const longRunRequest = "請逐一讀取所有檔案，最後只回報異常的製令"

// requestPositions 回傳這次要求在請求中的位置；-1 代表由 UserPrompt 放在最後。
func requestPositions(request domain.ModelRequest) []int {
	var positions []int
	for index, message := range request.History {
		if message.Role == "user" && strings.TrimSpace(message.Content) == longRunRequest {
			positions = append(positions, index)
		}
	}
	if strings.TrimSpace(request.UserPrompt) == longRunRequest {
		positions = append(positions, -1)
	}
	return positions
}

// Run 中途壓縮後，要求仍須排在它之後的進度前面。移到最後會讓模型以為使用者又問了
// 一次，每一輪的前綴也都會改變。
func TestCurrentRequestKeepsItsPlaceAfterCompaction(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	summaries := 0
	var requests []domain.ModelRequest
	model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
		if request.Metadata["phase"] == "context_compaction" {
			summaries++
			return domain.ModelResponse{Content: "摘要：已讀取部分檔案"}, nil
		}
		requests = append(requests, request)
		if len(requests) > 20 {
			return domain.ModelResponse{Content: "沒有異常"}, nil
		}
		id := fmt.Sprintf("call_%d", len(requests))
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: "file_read", Arguments: map[string]any{"path": id}}}}, nil
	}}
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: strings.Repeat("資料", 700)}, nil
	}}
	runner := &Runner{Model: model, Tools: tools, Sessions: sessions, ToolCallMode: ToolCallModeNative, SystemPrompt: "system"}
	runner.Context = &ContextManager{Model: model, Sessions: sessions, Logger: logging.Discard(), Config: ContextConfig{MaxHistoryCharacters: 9_000}}
	if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: longRunRequest}, nil); err != nil {
		t.Fatal(err)
	}
	if summaries == 0 {
		t.Fatalf("情境沒有觸發壓縮：%d 次請求，最後 %s", len(requests), historySummary(requests[len(requests)-1].History))
	}
	changed := 0
	for index, request := range requests {
		positions := requestPositions(request)
		if len(positions) != 1 {
			t.Fatalf("第 %d 次請求有 %d 份使用者要求", index+1, len(positions))
		}
		if index > 0 && positions[0] < 0 {
			t.Errorf("第 %d 次請求把使用者要求移到工具結果之後", index+1)
		}
		if index > 0 && comparePromptPrefix(fingerprintRequest(requests[index-1]), fingerprintRequest(request)).Status == "changed" {
			changed++
		}
	}
	if changed > summaries {
		t.Errorf("前綴改變 %d 次，壓縮只有 %d 次", changed, summaries)
	}
}

// 送出前的字數裁切會移除最舊的訊息，但不可連同這次的要求一起移除。
func TestCurrentRequestSurvivesHistoryTrimming(t *testing.T) {
	runner := &Runner{Context: &ContextManager{Config: ContextConfig{MaxHistoryCharacters: 6_000}}}
	for name, content := range map[string]string{"short": longRunRequest, "long": longRunRequest + strings.Repeat("長", 20_000)} {
		current := domain.Message{ID: "msg_current", Role: "user", Content: content}
		messages := []domain.Message{{ID: "old", Role: "user", Content: "舊問題"}, current}
		for index := 0; index < 8; index++ {
			id := fmt.Sprintf("call_%d", index)
			messages = append(messages,
				domain.Message{ID: "a" + id, Role: "assistant", ToolCalls: []domain.ToolCall{{ID: id, Name: "file_read"}}},
				domain.Message{ID: "t" + id, Role: "tool", ToolCallID: id, ToolName: "file_read", Content: strings.Repeat("資料", 500)})
		}
		history, userPrompt := splitCurrentUserMessage(messages, current)
		got := runner.fitHistory(history, current, userPrompt, logging.Discard(), 3, testSession())
		if len(got) < 3 || got[0].ID != current.ID || !strings.HasPrefix(got[0].Content, longRunRequest) {
			t.Fatalf("%s：裁切後遺失使用者要求：%s", name, historySummary(got))
		}
		if total := historyCharacters(got); total > 6_000 {
			t.Errorf("%s：裁切後仍有 %d 字", name, total)
		}
		if got[1].Role != "assistant" || got[len(got)-1].ToolCallID != "call_7" {
			t.Errorf("%s：保留範圍不正確：%s", name, historySummary(got))
		}
		assertToolCallProtocol(t, got)
	}
}
