package harness

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 固定內容占去大半的小視窗，還放得下時不可為了省下一點內容就多付一次摘要；超過預算時仍要壓縮。
func TestCompactionWaitsUntilItIsWorthwhile(t *testing.T) {
	for _, step := range []struct {
		name          string
		older, newest int
		compacted     bool
	}{
		{"放得下但省不了多少", 40, 80, false},
		{"放得下而且省得夠多", 180, 1, true},
		{"已超過預算", 40, 260, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			session := testSession()
			sessions := newMemorySessions(session)
			appendTestMessage(t, sessions, domain.Message{Role: "user", Content: strings.Repeat("舊", step.older)})
			appendTestMessage(t, sessions, domain.Message{Role: "assistant", Content: strings.Repeat("新", step.newest)})
			model := &scriptedModel{responses: []domain.ModelResponse{{Content: "摘要"}}}
			system := strings.Repeat("固", 1_000-220)
			manager := &ContextManager{Model: model, Sessions: sessions, Config: ContextConfig{MaxEstimatedTokens: 1_000, RetainMessages: 1}}
			history, err := sessions.ListMessages(context.Background(), session.ID)
			if err != nil {
				t.Fatal(err)
			}
			estimated := estimateRequestTokens(manager.counter(), system, history, nil)
			if step.name != "已超過預算" && (estimated < 900 || estimated >= 1_000) {
				t.Fatalf("情境不成立：估計 %d，應介於 900 與 1,000", estimated)
			}
			window, err := manager.Build(context.Background(), session, system, nil)
			if err != nil && !step.compacted {
				t.Fatal(err)
			}
			if got := len(model.requests) > 0; got != step.compacted {
				t.Fatalf("估計 %d：摘要請求 = %v，應為 %v", estimated, got, step.compacted)
			}
			if !step.compacted && len(window.Messages) != 2 {
				t.Errorf("沒有壓縮時應保留全部歷史：%d 則", len(window.Messages))
			}
		})
	}
}

// 摘要指示可以借用輸出保留，但不可占用已宣告的輸出上限，也不可超過視窗。
func TestSummaryBudgetBorrowsOnlySpareOutput(t *testing.T) {
	for name, step := range map[string]struct {
		capabilities domain.ModelCapabilities
		budget, want int
	}{
		"沒有宣告輸出":   {domain.ModelCapabilities{ContextWindow: 16_384}, 12_288, 13_288},
		"輸出占滿保留":   {domain.ModelCapabilities{ContextWindow: 16_384, MaxOutputTokens: 4_096}, 12_288, 12_288},
		"輸出只占一部分":  {domain.ModelCapabilities{ContextWindow: 16_384, MaxOutputTokens: 3_596}, 12_288, 12_788},
		"沒有宣告視窗":   {domain.ModelCapabilities{}, 12_288, 13_288},
		"自訂預算大於後備": {domain.ModelCapabilities{}, 40_000, 40_000},
	} {
		manager := &ContextManager{Capabilities: fixedCapabilities(step.capabilities)}
		if got := manager.summaryBudget(context.Background(), testSession(), step.budget); got != step.want {
			t.Errorf("%s：%d，應為 %d", name, got, step.want)
		}
	}
}

// 小視窗會立刻移除過期註記；摘要請求仍要能重組出上一次送出的內容。
func TestSentNotesSurviveExpiry(t *testing.T) {
	notes := &runNotes{}
	notes.setState(noteFacts, "固定狀態", "")
	notes.setState(notePlanProgress, "進度一", "")
	notes.prepare()
	history := noteHistory("u1", "a1")
	sent := noteLayout(notes.weave(history))
	notes.setState(notePlanProgress, "進度二", "")
	notes.prepare()
	if got := noteLayout(notes.sentWith(history).weave(history)); got != sent {
		t.Fatalf("重組的內容不同：\n原本 %s\n現在 %s", sent, got)
	}
	next := notes.nextRun()
	if got := noteLayout(next.sentWith(history).weave(history)); got != sent {
		t.Errorf("下一個 Run 重組的內容不同：%s", got)
	}
	if got := noteLayout(notes.weave(noteHistory("u1", "a1", "a2"))); !strings.Contains(got, "進度二") || strings.Contains(got, "進度一") {
		t.Errorf("重組影響了真正要送出的註記：%s", got)
	}
}

// 小視窗依計畫工作時，每次摘要請求都只在上一次請求之後加上摘要指示。
func TestPlannedWorkSummarizesFromCache(t *testing.T) {
	const turns = 24
	session := testSession()
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := domain.NewPlan(session.ID, domain.CreatePlanInput{Title: "檢查檔案", Objective: "找出異常", Steps: []domain.CreatePlanStepInput{{Title: "讀取檔案", Verification: "全部讀取"}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	plan.Steps[0].Status = domain.PlanStepStatusInProgress
	if plan, err = plans.Create(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	server := newPromptCacheServer(t, "chat", func(request int) (string, string) {
		if request >= turns {
			return "", ""
		}
		if request%3 == 0 {
			return "plan_step_update", fmt.Sprintf(`{"step_id":%q,"status":"in_progress","evidence":"第 %d 次"}`, plan.Steps[0].ID, request)
		}
		return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
	})
	server.summary = cachedSummaryOpen + "已讀取較早的檔案" + cachedSummaryClose
	runner, session := promptCacheRunner(t, server)
	session.LockPlans = true
	runner.Plans = plans
	// 計畫工具的結果在送出前會精簡；摘要請求也要套用，否則從這則結果起就對不上。
	payload := fmt.Sprintf(`{"plan":{"id":%q,"current_step_id":%q,"status":"active","steps":[{"title":%q}]}}`, plan.ID, plan.Steps[0].ID, strings.Repeat("步驟說明", 60))
	tools := runner.Tools.(*fakeTools)
	tools.definitions = append(tools.definitions, domain.ToolDefinition{Name: "plan_step_update", InputSchema: map[string]any{"type": "object"}})
	read := tools.execute
	tools.execute = func(ctx context.Context, session domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		if call.Name == "plan_step_update" {
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: payload}, nil
		}
		return read(ctx, session, call)
	}
	runner.Budget.MaxTurns = turns
	runner.Context.Capabilities = fixedCapabilities{ContextWindow: 8_192, ReusesPrefix: true}
	if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: "依計畫檢查檔案"}, nil); err != nil {
		t.Fatal(err)
	}
	summaries, condensed := 0, false
	previous, _ := promptSegments(t, server.bodies[0])
	for index, body := range server.bodies[1:] {
		segments, _ := promptSegments(t, body)
		if isCachedSummaryBody(body) {
			summaries++
			condensed = condensed || strings.Contains(string(body), `\"current_step_id\"`)
			assertExtends(t, fmt.Sprintf("第 %d 次的摘要請求", index+2), previous, segments)
		} else if strings.Contains(string(body), "context compactor") {
			t.Errorf("第 %d 次改用了獨立的摘要請求", index+2)
		}
		previous = segments
	}
	if summaries < 2 || !condensed {
		t.Fatalf("情境不完整：%d 次請求，%d 次摘要，含計畫結果 = %v", len(server.bodies), summaries, condensed)
	}
}

// 容量早就知道卻仍被拒收，代表估算偏低；重試前一定要壓縮，否則會送出相同的內容再失敗一次。
func TestRejectedInputForcesCompaction(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	sessions := newMemorySessions(session)
	for index := range 8 {
		appendTestMessage(t, sessions, domain.Message{Role: "user", Content: fmt.Sprintf("第 %d 個問題", index)})
		appendTestMessage(t, sessions, domain.Message{Role: "assistant", Content: fmt.Sprintf("第 %d 個回答", index)})
	}
	rejections, summaries := 0, 0
	model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
		if request.Metadata["phase"] == "context_compaction" {
			summaries++
			return domain.ModelResponse{Content: "摘要"}, nil
		}
		if summaries == 0 {
			rejections++
			return domain.ModelResponse{}, contextLimitRejection(65_536)
		}
		return domain.ModelResponse{Content: "完成"}, nil
	}}
	runner := &Runner{Model: model, Tools: &fakeTools{}, Sessions: sessions, ToolCallMode: ToolCallModeNative, SystemPrompt: "system"}
	runner.Context = &ContextManager{Model: model, Sessions: sessions, Capabilities: fixedWindow(65_536)}
	result, err := runner.Run(context.Background(), Input{Session: session, UserInput: "繼續"}, nil)
	if err != nil || result.Message.Content != "完成" || rejections != 1 || summaries != 1 {
		t.Fatalf("回答 %q，拒收 %d 次，摘要 %d 次：%v", result.Message.Content, rejections, summaries, err)
	}
}
