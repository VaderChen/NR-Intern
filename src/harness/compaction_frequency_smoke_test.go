package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"strings"
	"testing"
)

type callbackModel struct {
	stream func(domain.ModelRequest) (domain.ModelResponse, error)
}

func (m *callbackModel) Stream(_ context.Context, request domain.ModelRequest, _ ports.ModelEventSink) (domain.ModelResponse, error) {
	return m.stream(request)
}

func countCompactions(t *testing.T, resultSize, turns int, config ContextConfig) int {
	t.Helper()
	server := newPromptCacheServer(t, "chat", func(int) (string, string) { return "", "" })
	runner, session := promptCacheRunner(t, server)
	runner.Context.Config = config
	calls, summaries := 0, 0
	model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
		if request.Metadata["phase"] == "context_compaction" {
			summaries++
			return domain.ModelResponse{Content: "摘要"}, nil
		}
		calls++
		if calls > turns {
			return domain.ModelResponse{Content: "完成"}, nil
		}
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: fmt.Sprintf("call_%d", calls), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprint(calls)}}}}, nil
	}}
	runner.Model, runner.Context.Model = model, model
	runner.Tools.(*fakeTools).execute = func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: fmt.Sprintf("%v ", call.Arguments["path"]) + strings.Repeat("a", resultSize)}, nil
	}
	if _, err := runner.Run(context.Background(), Input{RunID: "run", Session: session, UserInput: "讀取檔案"}, nil); err != nil {
		t.Fatal(err)
	}
	return summaries
}

// 壓縮後必須留下成長空間。若仍貼著上限，每個工具結果都會再觸發一次摘要請求，
// 上游的提示快取也每一輪都失效。
func TestCompactionLeavesHeadroomSmoke(t *testing.T) {
	const turns = 80
	for _, step := range []struct {
		name       string
		resultSize int
		limit      int
		config     ContextConfig
	}{
		{"字元閘門/8000", 8_000, 20, ContextConfig{MaxEstimatedTokens: 200_000}},
		{"字元閘門/16000", 16_000, 30, ContextConfig{MaxEstimatedTokens: 200_000}},
		{"token 閘門/4000", 4_000, 15, ContextConfig{MaxEstimatedTokens: 16_000, MaxHistoryCharacters: 10_000_000}},
		{"token 閘門/8000", 8_000, 25, ContextConfig{MaxEstimatedTokens: 16_000, MaxHistoryCharacters: 10_000_000}},
	} {
		t.Run(step.name, func(t *testing.T) {
			got := countCompactions(t, step.resultSize, turns, step.config)
			t.Logf("%d 回合摘要 %d 次", turns, got)
			if got == 0 || got > step.limit {
				t.Fatalf("摘要 %d 次，預期 1 到 %d 次", got, step.limit)
			}
		})
	}
}
