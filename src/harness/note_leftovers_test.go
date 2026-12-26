package harness

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"strings"
	"testing"
)

// 對話越長，移除過期註記要重新計算的內容越多；固定上限會讓長對話反覆整段重算。
func TestNoteLeftoversScaleWithTheConversation(t *testing.T) {
	for _, test := range []struct {
		name                    string
		inputTokens, history    int
		smallWindow, prefixLost bool
		want                    int
	}{
		{name: "短對話維持固定額度", inputTokens: 8_000, history: 2_000_000, want: minNoteLeftovers},
		{name: "長對話依輸入量放寬", inputTokens: 160_000, history: 2_000_000, want: 40_000},
		{name: "不超過歷史上限的一成", inputTokens: 160_000, history: 200_000, want: 20_000},
		{name: "歷史上限很小時也受限", inputTokens: 0, history: 50_000, want: 5_000},
		{name: "小視窗不保留", inputTokens: 160_000, history: 2_000_000, smallWindow: true},
		{name: "整段本來就要重算時不保留", inputTokens: 160_000, history: 2_000_000, prefixLost: true},
	} {
		if got := noteLeftovers(test.inputTokens, test.history, test.smallWindow, test.prefixLost); got != test.want {
			t.Errorf("%s：%d，應為 %d", test.name, got, test.want)
		}
	}
}

func TestPrefixLostOnlyWhenHistoryCannotBeReused(t *testing.T) {
	read, write := domain.ToolDefinition{Name: "file_read"}, domain.ToolDefinition{Name: "file_write"}
	runner := &Runner{}
	if runner.prefixLost("s", "p", "m", []domain.ToolDefinition{read}) {
		t.Fatal("沒有前一次請求時不可視為已失效：服務重新啟動後上游可能仍有快取")
	}
	runner.trackPromptPrefix(domain.ModelRequest{SessionID: "s", ProviderID: "p", Model: "m", Tools: []domain.ToolDefinition{read}})
	deferred := write
	deferred.Deferred = true
	for _, test := range []struct {
		name, session, model string
		tools                []domain.ToolDefinition
		want                 bool
	}{
		{"相同", "s", "m", []domain.ToolDefinition{read}, false},
		{"只宣告的工具不在開頭", "s", "m", []domain.ToolDefinition{read, deferred}, false},
		{"加入工具", "s", "m", []domain.ToolDefinition{read, write}, true},
		{"換模型", "s", "other", []domain.ToolDefinition{read}, true},
		{"其他對話", "t", "m", []domain.ToolDefinition{read, write}, false},
	} {
		if got := runner.prefixLost(test.session, "p", test.model, test.tools); got != test.want {
			t.Errorf("%s：%v，應為 %v", test.name, got, test.want)
		}
	}
}

// 整合檢查：大量狀態變動時，每一輪請求都要以上一輪為開頭。
func TestLongRunKeepsHistoryPrefixWhileNotesChange(t *testing.T) {
	const turns = 24
	responses := make([]domain.ModelResponse, 0, turns+1)
	for index := range turns {
		responses = append(responses, domain.ModelResponse{
			ToolCalls: []domain.ToolCall{{ID: fmt.Sprintf("c%d", index), Name: "file_write", Arguments: map[string]any{
				"path": fmt.Sprintf("%s-%d.md", strings.Repeat("長路徑", 60), index), "content": "x"}}},
			Usage: domain.Usage{InputTokens: 200_000},
		})
	}
	responses = append(responses, domain.ModelResponse{Content: "完成。"})
	model := &scriptedModel{responses: responses}
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_write", Capabilities: []string{"atomic-replace"}}, {Name: "file_read", ReadOnly: true}},
		execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
		}}
	runner := newTestRunner(newMemorySessions(testSession()), model, tools)
	runner.Budget.MaxTurns = turns + 4
	if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "寫入檔案"}, nil); err != nil {
		t.Fatal(err)
	}
	for index := 1; index < len(model.requests); index++ {
		report := comparePromptPrefix(fingerprintRequest(model.requests[index-1]), fingerprintRequest(model.requests[index]))
		if report.Status != prefixExtended {
			t.Errorf("第 %d 次請求無法重用上一次：%+v", index+1, report)
		}
	}
}
