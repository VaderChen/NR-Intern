package harnessagent

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	harnesscore "AgenticService/src/harness"
	"AgenticService/src/ports"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type forkModel struct {
	requests []domain.ModelRequest
	answers  []domain.ModelResponse
}

func (m *forkModel) Stream(_ context.Context, request domain.ModelRequest, _ ports.ModelEventSink) (domain.ModelResponse, error) {
	m.requests = append(m.requests, request)
	if len(m.answers) == 0 {
		return domain.ModelResponse{Content: fmt.Sprintf("回答 %d", len(m.requests)), Usage: domain.Usage{InputTokens: 100, CacheReadTokens: 90}}, nil
	}
	answer := m.answers[0]
	m.answers = m.answers[1:]
	return answer, nil
}

// texts 是請求中依序排列的內容，用來判斷下一個請求能不能重用它。
func (m *forkModel) texts(index int) []string {
	request := m.requests[index]
	result := []string{request.SystemPrompt + request.HostPrompt + request.ToolPrompt + request.PhasePrompt + request.ContextPrompt}
	for _, message := range request.History {
		result = append(result, message.Role+"\n"+message.Content)
	}
	if request.UserPrompt != "" {
		result = append(result, "user\n"+request.UserPrompt)
	}
	return result
}

type forkTools struct{}

func (forkTools) Definitions(context.Context, domain.Session) ([]domain.ToolDefinition, error) {
	return []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, nil
}

func (forkTools) Execute(_ context.Context, session domain.Session, call domain.ToolCall, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "位置 " + session.Metadata["workspace_root"].(string)}, nil
}

func assertReuses(t *testing.T, name string, before, after []string) {
	t.Helper()
	if len(after) <= len(before) {
		t.Fatalf("%s：後面的請求只有 %d 段，前面有 %d 段", name, len(after), len(before))
	}
	for index := range before {
		if before[index] != after[index] {
			t.Fatalf("%s：第 %d 段不同\n前：%s\n後：%s", name, index, before[index], after[index])
		}
	}
}

// 分支的第一個請求完整沿用來源當時的內容：從最後建立時沿用最後一次請求，從較早的回答建立時沿用到那裡，
// 之後才出現的註記與回答不會混進來。
func TestForkedSessionReusesThePrompt(t *testing.T) {
	ctx := context.Background()
	sessions, err := filestore.NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	model := &forkModel{}
	today := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	start := func() *Agent {
		runner := &harnesscore.Runner{Model: model, Tools: forkTools{}, Sessions: sessions, SystemPrompt: "system",
			Context: &harnesscore.ContextManager{Model: model, Sessions: sessions}, Budget: domain.RunBudget{MaxTurns: 4}, Clock: func() time.Time { return today }}
		agent, err := New(domain.AgentDescriptor{ID: "general-agent"}, sessions, runner)
		if err != nil {
			t.Fatal(err)
		}
		return agent
	}
	agent := start()
	source, err := agent.CreateSession(ctx, domain.CreateSessionInput{Title: "來源", WorkspaceID: "workspace_1", ProviderID: "p", Model: "m", ThinkingMode: "high", LockPlans: true,
		Metadata: map[string]any{"memory_scope": "shared", "schedule_id": "schedule_1", "schedule_name": "每日"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.SetPermanentToolApproval(ctx, source.ID, true); err != nil {
		t.Fatal(err)
	}
	runs := 0
	ask := func(session domain.Session, question string) (last int) {
		t.Helper()
		runs++
		if _, err := agent.Run(ctx, domain.RunInput{RunID: fmt.Sprintf("run_%d", runs), SessionID: session.ID, UserInput: question,
			Metadata: map[string]any{"sandbox_roots": []string{session.Metadata["workspace_root"].(string)}}}, func(domain.EngineEvent) error { return nil }); err != nil {
			t.Fatal(err)
		}
		return len(model.requests) - 1
	}
	model.answers = []domain.ModelResponse{{ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "file_read", Arguments: map[string]any{"path": "a"}}}}}
	ask(source, "第一題")
	today = today.AddDate(0, 0, 1) // 日期改變會多一則註記。
	second := ask(source, "第二題")
	messages, err := agent.ListMessages(ctx, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	middle := messages[len(messages)-1].ID
	today = today.AddDate(0, 0, 1)
	third := ask(source, "第三題")

	for _, restart := range []bool{false, true} {
		for _, test := range []struct {
			name, message string
			reused        int
		}{{"從最後建立", "", third}, {"從較早的回答建立", middle, second}} {
			name := fmt.Sprintf("%s，重新啟動 %v", test.name, restart)
			if restart {
				agent = start()
			}
			forked, err := agent.ForkSession(ctx, source.ID, domain.ForkSessionInput{MessageID: test.message, Title: name})
			if err != nil {
				t.Fatal(err)
			}
			if restart { // 分支建立後還沒有提問就重新啟動。
				agent = start()
			}
			if forked.Title != name || forked.Model != "m" || forked.ThinkingMode != "high" || !forked.LockPlans || forked.PermanentToolApproval ||
				forked.Metadata["memory_scope"] != "shared" || forked.Metadata["schedule_id"] != nil || forked.Metadata["schedule_name"] != nil {
				t.Errorf("%s：設定不符 %+v", name, forked)
			}
			first := model.texts(ask(forked, "換個方向"))
			assertReuses(t, name, model.texts(test.reused), first)
			joined := strings.Join(first, "\n")
			if strings.Contains(joined, "第三題") != (test.message == "") {
				t.Errorf("%s：分支包含的內容不符", name)
			}
			// 工具結果提到來源的資料夾，要說明檔案現在的位置。
			if !strings.Contains(joined, "## 對話分支") || !strings.Contains(joined, filepath.Base(filepath.Dir(forked.Metadata["workspace_root"].(string)))) {
				t.Errorf("%s：沒有說明資料夾的新位置", name)
			}
			if again := model.texts(ask(forked, "再繼續")); strings.Count(strings.Join(again, "\n"), "## 對話分支") != 1 {
				t.Errorf("%s：重複說明資料夾的位置", name)
			}
		}
	}

	// 來源不受影響。
	assertReuses(t, "來源", model.texts(third), model.texts(ask(source, "第四題")))
	if remaining, err := agent.ListMessages(ctx, source.ID); err != nil || strings.Contains(fmt.Sprint(remaining), "換個方向") {
		t.Errorf("分支的內容出現在來源：%v", err)
	}
}

func TestForkSessionRejectsMessagesOutsideTheConversation(t *testing.T) {
	agent, session, sessions := newRetractTestAgent(t)
	appendTestMessage(t, sessions, session.ID, "msg_1", "user", "第一個問題")
	appendTestMessage(t, sessions, session.ID, "msg_2", "user", "撤回的問題")
	if _, err := agent.RetractMessages(context.Background(), session.ID, "msg_2"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"msg_2", "missing"} {
		if _, err := agent.ForkSession(context.Background(), session.ID, domain.ForkSessionInput{MessageID: id}); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s：回傳 %v", id, err)
		}
	}
	directories, err := os.ReadDir(filepath.Dir(filepath.Dir(session.Metadata["workspace_root"].(string))))
	if err != nil || len(directories) != 1 {
		t.Errorf("留下 %d 個對話目錄：%v", len(directories), err)
	}
}
