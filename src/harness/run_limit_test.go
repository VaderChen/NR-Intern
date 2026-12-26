package harness

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func historyTexts(request domain.ModelRequest) []string {
	texts := []string{}
	for _, message := range request.History {
		texts = append(texts, message.Role+":"+message.Content)
	}
	if request.UserPrompt != "" {
		texts = append(texts, "user:"+request.UserPrompt)
	}
	return texts
}

// 上限快到時提醒一次，最後一個回合請模型交代進度；提醒只能追加，不能改寫先前送出的內容。
func TestRunRemindsBeforeTurnLimit(t *testing.T) {
	const turns = 10
	sessions := newMemorySessions(testSession())
	model := &scriptedModel{}
	for turn := 1; turn < turns; turn++ {
		model.responses = append(model.responses, domain.ModelResponse{ToolCalls: []domain.ToolCall{{
			ID: fmt.Sprintf("call_%d", turn), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprintf("%d.txt", turn)},
		}}})
	}
	model.responses = append(model.responses, domain.ModelResponse{Content: "已讀取九個檔案，還有其他檔案未讀。"})
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "內容 " + call.ID}, nil
	}}
	runner := newTestRunner(sessions, model, tools)
	runner.Budget.MaxTurns = turns
	result, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "讀取檔案"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Message.Content != "已讀取九個檔案，還有其他檔案未讀。" || len(model.requests) != turns {
		t.Fatalf("回答 = %q，請求數 = %d", result.Message.Content, len(model.requests))
	}
	for index, request := range model.requests {
		turn, text := index+1, strings.Join(historyTexts(request), "\n")
		want := 0
		if turn > turns-closingTurns {
			want = 1
		}
		if got := strings.Count(text, "還剩 5 個"); got != want {
			t.Errorf("第 %d 回合有 %d 則上限提醒，應為 %d", turn, got, want)
		}
		if got := strings.Contains(text, "這次執行的最後一個回合"); got != (turn == turns) {
			t.Errorf("第 %d 回合的收尾要求 = %v", turn, got)
		}
		if index == 0 {
			continue
		}
		previous, current := historyTexts(model.requests[index-1]), historyTexts(request)
		if len(current) < len(previous) || !slices.Equal(current[:len(previous)], previous) {
			t.Errorf("第 %d 回合改寫了先前送出的內容", turn)
		}
	}
}

// 使用者要求繼續時，上一次的「不要再呼叫工具」不能繼續約束新的 Run。
func TestRunLimitNoteRetiresInNextRun(t *testing.T) {
	model := &scriptedModel{}
	for turn := 1; turn <= minTurnsForClosing; turn++ {
		model.responses = append(model.responses, domain.ModelResponse{ToolCalls: []domain.ToolCall{{
			ID: fmt.Sprintf("call_%d", turn), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprintf("%d.txt", turn)},
		}}})
	}
	model.responses = append(model.responses, domain.ModelResponse{Content: "完成"})
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "內容 " + call.ID}, nil
	}}
	runner := newTestRunner(newMemorySessions(testSession()), model, tools)
	runner.Budget.MaxTurns = minTurnsForClosing
	for _, text := range []string{"讀取檔案", "繼續"} {
		if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: text}, nil); err != nil {
			t.Fatal(err)
		}
	}
	text := strings.Join(historyTexts(model.lastRequest()), "\n")
	limit, retired := strings.LastIndex(text, "請不要再呼叫工具"), strings.LastIndex(text, "「執行上限提醒」屬於先前的工作，不再是目前狀態")
	if retired < 0 || retired < limit {
		t.Fatalf("下一個 Run 沒有註明提醒已不適用：%s", text)
	}
}

func TestClosingNoteCoversOtherLimits(t *testing.T) {
	start := time.Now()
	for name, test := range map[string]struct {
		budget  domain.RunBudget
		elapsed time.Duration
		use     func(*runBudgetTracker)
		want    string
	}{
		"時間":   {budget: domain.RunBudget{MaxWallClock: time.Hour}, elapsed: 55 * time.Minute, want: "時間上限只剩不到一成"},
		"用量":   {budget: domain.RunBudget{MaxTokens: 100}, use: func(t *runBudgetTracker) { t.tokens = 95 }, want: "token 額度只剩不到一成"},
		"工具":   {budget: domain.RunBudget{MaxToolCalls: 20}, use: func(t *runBudgetTracker) { t.addToolCalls(18) }, want: "工具呼叫額度剩 2 次"},
		"還很充裕": {budget: domain.RunBudget{MaxWallClock: time.Hour, MaxTokens: 100, MaxToolCalls: 20}, elapsed: 30 * time.Minute},
		"未設上限": {elapsed: 100 * time.Hour},
		"上限很小": {budget: domain.RunBudget{MaxTurns: 3}, use: func(t *runBudgetTracker) { t.startTurn(2) }},
	} {
		t.Run(name, func(t *testing.T) {
			tracker := newRunBudgetTracker(test.budget, start)
			tracker.startTurn(1)
			if test.use != nil {
				test.use(tracker)
			}
			first, second := tracker.closingNote(start.Add(test.elapsed)), tracker.closingNote(start.Add(test.elapsed))
			if test.want == "" && first != "" || !strings.Contains(first, test.want) {
				t.Errorf("提醒 = %q，應包含 %q", first, test.want)
			}
			if second != "" {
				t.Errorf("同一種上限重複提醒：%q", second)
			}
		})
	}
}

// 最後一個回合沒有機會再修正；把回答藏起來，使用者就只會看到固定的暫停說明。
func TestLastTurnAnswerStaysVisible(t *testing.T) {
	const answer = "已完成草稿，尚未執行測試。"
	t.Run("計畫未完成", func(t *testing.T) {
		session := testSession()
		session.LockPlans = true
		sessions := newMemorySessions(session)
		plans, err := filestore.NewPlanRepository(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		plan, err := domain.NewPlan(session.ID, domain.CreatePlanInput{Title: "計畫", Steps: []domain.CreatePlanStepInput{{Title: "修改", Verification: "測試通過"}}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := plans.Create(context.Background(), plan); err != nil {
			t.Fatal(err)
		}
		runner := newTestRunner(sessions, &scriptedModel{responses: []domain.ModelResponse{{Content: answer}}}, &fakeTools{})
		runner.Plans, runner.Budget.MaxTurns = plans, 1
		result, err := runner.Run(context.Background(), Input{Session: session, UserInput: "執行"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.BudgetExceeded == nil || result.BudgetExceeded.Resource != domain.RunBudgetResourceTurns {
			t.Errorf("結果沒有標示為達到回合上限：%+v", result.BudgetExceeded)
		}
		messages, _ := sessions.ListMessages(context.Background(), session.ID)
		if !slices.ContainsFunc(messages, func(message domain.Message) bool {
			return message.Content == answer && message.Metadata["internal"] != true
		}) {
			t.Errorf("模型的進度說明沒有保留給使用者：%+v", messages)
		}
	})
	t.Run("工具失敗", func(t *testing.T) {
		model := &scriptedModel{responses: []domain.ModelResponse{
			{ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "file_read"}}}, {Content: answer},
		}}
		tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "no such file", IsError: true}, nil
		}}
		runner := newTestRunner(newMemorySessions(testSession()), model, tools)
		runner.MaxCompletionChecks, runner.Budget.MaxTurns = 1, 2
		result, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "讀檔"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.Message.Content != answer || result.Completion == nil || len(result.Completion.UnresolvedFailures) != 1 {
			t.Errorf("回答 = %q，完成狀態 = %+v", result.Message.Content, result.Completion)
		}
	})
}

// 日期一天只附加一次；換日時追加新的一則，先前的內容不變。
func TestDateNoteFollowsClock(t *testing.T) {
	sessions := newMemorySessions(testSession())
	model := &scriptedModel{responses: []domain.ModelResponse{{Content: "好"}}}
	runner := newTestRunner(sessions, model, &fakeTools{})
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, time.FixedZone("", 8*3600))
	runner.Clock = func() time.Time { return now }
	run := func(text string) string {
		t.Helper()
		if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: text}, nil); err != nil {
			t.Fatal(err)
		}
		return strings.Join(historyTexts(model.lastRequest()), "\n")
	}
	first := run("今天有哪些工作")
	if !strings.Contains(first, "今天是 2026-03-01（星期日，時區 UTC+08:00）") {
		t.Fatalf("沒有告訴模型日期：%s", first)
	}
	now = now.Add(5 * time.Hour)
	second := run("繼續")
	if strings.Count(second, "今天是 ") != 1 || !strings.HasPrefix(second, first) {
		t.Fatalf("同一天重複附加日期，或改寫了先前的內容：%s", second)
	}
	now = now.Add(24 * time.Hour)
	third := run("繼續")
	if !strings.HasPrefix(third, second) || !strings.Contains(third[len(second):], "今天是 2026-03-02（星期一") {
		t.Fatalf("換日後沒有更新日期，或改寫了先前的內容：%s", third)
	}
}
