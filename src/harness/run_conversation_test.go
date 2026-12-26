package harness

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func assertExtends(t *testing.T, name string, earlier, later []string) {
	t.Helper()
	for index := range earlier {
		if index >= len(later) || earlier[index] != later[index] {
			got := "（沒有內容）"
			if index < len(later) {
				got = later[index]
			}
			t.Fatalf("%s改寫了第 %d/%d 段：\n原本 %.200s\n現在 %.200s", name, index+1, len(earlier), earlier[index], got)
		}
	}
}

// 執行中壓縮之後，摘要請求與下一個 Run 都要沿用上一次請求的開頭；只有壓縮本身可以改寫。
func TestConversationKeepsPromptPrefixAcrossRunsSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses", "text"} {
		t.Run(protocol, func(t *testing.T) {
			text := protocol == "text"
			if text {
				protocol = "chat"
			}
			answered := map[int]bool{12: true, 15: true, 18: true}
			server := newPromptCacheServer(t, protocol, func(request int) (string, string) {
				if answered[request] {
					return "", ""
				}
				return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
			})
			server.summary = cachedSummaryOpen + "已讀取較早的檔案" + cachedSummaryClose
			runner, session := promptCacheRunner(t, server)
			runner.Context.Config = ContextConfig{MaxHistoryCharacters: 12_000}
			if text {
				runner.Context.Capabilities = fixedCapabilities{ContextWindow: 1_000_000, TextToolThinking: []string{""}}
			}
			for run := range 3 {
				if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: fmt.Sprintf("第 %d 個要求", run+1)}, nil); err != nil {
					t.Fatal(err)
				}
			}
			summaries := 0
			previous, _ := promptSegments(t, server.bodies[0])
			for index, body := range server.bodies[1:] {
				segments, _ := promptSegments(t, body)
				if isCachedSummaryBody(body) {
					// 只在上一次請求之後加上摘要指示，不帶入還沒進快取的新內容。
					assertExtends(t, fmt.Sprintf("第 %d 次的摘要請求", index+2), previous, segments)
					if len(segments) != len(previous)+1 {
						t.Errorf("第 %d 次的摘要請求多了 %d 段，應只有摘要指示", index+2, len(segments)-len(previous))
					}
				} else if index > 0 && isCachedSummaryBody(server.bodies[index]) {
					if !strings.Contains(string(body), "已讀取較早的檔案") || strings.Count(string(body), "第 1 個要求") > 1 {
						t.Fatalf("第 %d 次請求沒有正確帶入摘要", index+2)
					}
				} else {
					assertExtends(t, fmt.Sprintf("第 %d 次請求", index+2), previous, segments)
				}
				if isCachedSummaryBody(body) {
					summaries++
				}
				previous = segments
			}
			ratios := promptCacheRatios(t, protocol, server.bodies)
			t.Logf("%d 次請求，摘要 %d 次，可命中比例 %.2f", len(server.bodies), summaries, ratios)
			if summaries == 0 || len(server.bodies) < 18 {
				t.Fatalf("情境不完整：%d 次請求，摘要 %d 次", len(server.bodies), summaries)
			}
			for index, body := range server.bodies {
				if isCachedSummaryBody(body) && ratios[index] < 0.8 {
					t.Errorf("第 %d 次的摘要請求只有 %.2f 可由快取供應", index+1, ratios[index])
				}
			}
		})
	}
}

// 沒有合格的摘要時退回獨立請求，而且同一個對話不再嘗試；沒有快取證據時完全不嘗試。
func TestCachedSummaryFallsBack(t *testing.T) {
	for _, step := range []struct {
		name     string
		reply    domain.ModelResponse
		cached   int
		local    bool
		attempts int
	}{
		{"沒有標記", domain.ModelResponse{Content: "我會繼續讀取檔案"}, 90, false, 1},
		{"被截斷", domain.ModelResponse{Content: cachedSummaryOpen + "寫到一半", StopReason: "length"}, 90, false, 1},
		{"呼叫工具", domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: "x", Name: "file_read"}}}, 90, false, 1},
		{"沒有快取", domain.ModelResponse{}, 0, false, 0},
		// 有些本機伺服器會重用開頭，但不在用量中回報；沒有合格的摘要時一樣只嘗試一次。
		{"本機伺服器沒有回報快取", domain.ModelResponse{Content: "我會繼續讀取檔案"}, 0, true, 1},
	} {
		t.Run(step.name, func(t *testing.T) {
			session := testSession()
			sessions := newMemorySessions(session)
			attempts, separate, calls := 0, 0, 0
			model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
				if strings.Contains(request.UserPrompt, cachedSummaryOpen) {
					attempts++
					return step.reply, nil
				}
				if request.Metadata["phase"] == "context_compaction" {
					separate++
					return domain.ModelResponse{Content: "獨立摘要"}, nil
				}
				if calls++; calls > 30 {
					return domain.ModelResponse{Content: "完成"}, nil
				}
				return domain.ModelResponse{
					ToolCalls: []domain.ToolCall{{ID: fmt.Sprintf("call_%d", calls), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprint(calls)}}},
					Usage:     domain.Usage{InputTokens: 100, CacheReadTokens: step.cached},
				}, nil
			}}
			tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
				return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: call.ID + strings.Repeat("資料", 700)}, nil
			}}
			runner := &Runner{Model: model, Tools: tools, Sessions: sessions, ToolCallMode: ToolCallModeNative, SystemPrompt: "system"}
			runner.Context = &ContextManager{Model: model, Sessions: sessions, Logger: logging.Discard(), Config: ContextConfig{MaxHistoryCharacters: 9_000}}
			runner.Context.Capabilities = fixedCapabilities{ReusesPrefix: step.local}
			if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: longRunRequest}, nil); err != nil {
				t.Fatal(err)
			}
			if attempts != step.attempts || separate < 2 {
				t.Errorf("沿用快取 %d 次（應為 %d）、獨立摘要 %d 次（應至少 2）", attempts, step.attempts, separate)
			}
			entry, err := sessions.LatestEntryOfType(context.Background(), session.ID, domain.SessionEntryCompaction)
			if err != nil || entry.Data["summary"] != "獨立摘要" {
				t.Errorf("寫入的摘要不正確：%v %v", entry.Data["summary"], err)
			}
		})
	}
}

// 摘要請求停在上一次請求的結尾；會被摘要取代的訊息無論如何都要包含在內。
func TestAlreadySentKeepsReplacedMessages(t *testing.T) {
	message := func(role string) domain.Message { return domain.Message{Role: role} }
	history := []domain.Message{message("user"), message("assistant"), message("tool"), message("assistant"), message("tool"), message("tool")}
	for name, step := range map[string]struct {
		messages       []domain.Message
		replaced, want int
	}{
		"排除新的工具結果":    {history, 1, 3},
		"新要求之前的回覆":    {append(slices.Clone(history), message("Assistant"), message("user")), 2, 6},
		"取代的範圍較長":     {history, 4, 4},
		"取代到最後一則回覆之前": {history, 3, 3},
		"沒有模型回覆":      {[]domain.Message{message("user"), message("user")}, 1, 1},
	} {
		if got := alreadySent(step.messages, step.replaced); got != step.want {
			t.Errorf("%s：%d，應為 %d", name, got, step.want)
		}
	}
}

// Run 的 token 額度快用完，或摘要指定了其他模型時，不可改用較長的完整請求。
func TestCachedSummaryRespectsLimits(t *testing.T) {
	session := testSession()
	budget := func(limit, used int) context.Context {
		return context.WithValue(context.Background(), runBudgetContextKey{}, &runBudgetTracker{budget: domain.RunBudget{MaxTokens: limit}, tokens: used})
	}
	for name, step := range map[string]struct {
		ctx    context.Context
		config ContextConfig
		tokens int
		want   bool
	}{
		"可用":     {context.Background(), ContextConfig{}, 80_000, true},
		"超過預算":   {context.Background(), ContextConfig{}, 99_500, false},
		"指定摘要模型": {context.Background(), ContextConfig{SummaryProviderID: "other", SummaryModel: "small"}, 80_000, false},
		"額度足夠":   {budget(1_000_000, 100_000), ContextConfig{}, 80_000, true},
		"額度不足":   {budget(300_000, 200_000), ContextConfig{}, 80_000, false},
	} {
		if got := canSummarizeFromCache(step.ctx, session, step.config, step.tokens, 100_000); got != step.want {
			t.Errorf("%s：%v，應為 %v", name, got, step.want)
		}
	}
}

// 先前 Run 停用副作用的限制不可延續到新的工作；沒有改變的狀態不必重送。
func TestRunNotesCarryToTheNextRun(t *testing.T) {
	notes := &runNotes{leftovers: minNoteLeftovers}
	notes.setState(notePlan, "## 計畫佇列\n甲", "計畫已不存在")
	notes.prepare()
	notes.weave(noteHistory())
	notes.setState(noteLoopGuard, loopGuardNote("重複寫入", false), "已解除")
	notes.addEvent(noteDirective, "請補上驗證")
	notes.prepare()
	first := notes.weave(noteHistory("u1", "a1"))
	notes.setState(noteFacts, "尚未送出的註記", "")

	next := notes.nextRun()
	next.leftovers = minNoteLeftovers
	next.setState(notePlan, "## 計畫佇列\n甲", "計畫已不存在")
	next.retirePrevious()
	next.prepare()
	second := next.weave(noteHistory("u1", "a1", "a2"))
	for index, message := range first {
		if second[index].Content != message.Content || second[index].ID != message.ID {
			t.Fatalf("第 %d 則被改寫：%q", index+1, second[index].Content)
		}
	}
	added := second[len(first):]
	if len(added) != 2 || added[0].ID != "a2" || strings.Count(added[1].Content, "屬於先前的工作") != 1 || !strings.Contains(added[1].Content, "目前已停止新的副作用操作") {
		t.Fatalf("新 Run 追加的內容不正確：%+v", added)
	}
	if strings.Contains(added[1].Content, "計畫佇列") || strings.Contains(added[1].Content, "尚未送出") {
		t.Errorf("重送了沒有改變或沒有送出的註記：%s", added[1].Content)
	}
	third := next.nextRun()
	third.setState(notePlan, "## 計畫佇列\n甲", "計畫已不存在")
	count := len(third.entries)
	third.retirePrevious()
	if len(third.entries) != count {
		t.Error("已標示失效的狀態又標示了一次")
	}
}

func TestOpeningRequestFollowsItsProgress(t *testing.T) {
	request := domain.Message{ID: "u1", Role: "user", Content: "原本的要求"}
	progress := noteHistory("a5", "a6")
	var opening openingRequest
	if got := opening.keep(append([]domain.Message{request}, progress...), progress, 0); len(got) != 3 || opening.message.ID != "u1" {
		t.Fatalf("沒有記下放回的要求：%+v", opening)
	}
	later := noteHistory("a5", "a6", "u2")
	kept := opening
	if got := kept.keep(later, later, 1_000); len(got) != 4 || got[0].ID != "u1" || got[1].ID != "a5" {
		t.Errorf("下一個 Run 遺失先前的要求：%s", historySummary(got))
	}
	for name, step := range map[string]struct {
		history []domain.Message
		limit   int
	}{"再次壓縮": {noteHistory("a6", "u2"), 0}, "超過上限": {later, 3}, "沒有歷史": {nil, 0}} {
		dropped := opening
		if got := dropped.keep(step.history, step.history, step.limit); len(got) != len(step.history) || dropped.before != "" {
			t.Errorf("%s：不應再放回舊要求：%s", name, historySummary(got))
		}
	}
}

// 計畫在兩個 Run 之間建立或結束時，固定指示不可改變；完整規則改以註記提供。
func TestPlansDoNotChangeFixedInstructions(t *testing.T) {
	ctx := context.Background()
	session := testSession()
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{responses: []domain.ModelResponse{{Content: "一"}, {Content: "二"}, {Content: "二之二"}, {Content: "二之三"}}}
	runner := newTestRunner(newMemorySessions(session), model, &fakeTools{definitions: []domain.ToolDefinition{{Name: "plan_create"}, {Name: "plan_step_update"}, {Name: "file_write"}}})
	runner.ToolCallMode, runner.Plans = ToolCallModeNative, plans
	if _, err := runner.Run(ctx, Input{Session: session, UserInput: "先說明現況"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := plans.Create(ctx, domain.Plan{ID: "plan_1", SessionID: session.ID, Title: "報表", Objective: "完成報表", Status: domain.PlanStatusActive, CurrentStepID: "step_1", Steps: []domain.PlanStep{{ID: "step_1", Title: "讀取", Status: domain.PlanStepStatusPending, Verification: "確認"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(ctx, Input{Session: session, UserInput: "這份計畫的目的是什麼"}, nil); err != nil {
		t.Fatal(err)
	}
	before, after := model.requests[0], model.requests[1]
	if report := comparePromptPrefix(fingerprintRequest(before), fingerprintRequest(after)); report.Status != "extended" {
		t.Errorf("建立計畫後前綴改變：%+v", report)
	}
	for _, want := range []string{"plan_get、plan_create 與 plan_step_update 是 Harness 控制工具", "目前必須採分段產出"} {
		if strings.Contains(after.PhasePrompt, want) || !slices.ContainsFunc(after.History, func(message domain.Message) bool { return strings.Contains(message.Content, want) }) {
			t.Errorf("計畫規則沒有以註記提供：%s", want)
		}
	}
}

// 重新提問時，被收回的訊息可能已在執行中被壓縮；它與後續進度都不可再送給模型。
func TestRetractedRequestIsNotRestoredAfterCompaction(t *testing.T) {
	ctx := context.Background()
	session := testSession()
	sessions := newMemorySessions(session)
	calls, summaries := 0, 0
	var last domain.ModelRequest
	model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
		if request.Metadata["phase"] == "context_compaction" {
			summaries++
			return domain.ModelResponse{Content: "較早的摘要"}, nil
		}
		last = request
		if calls++; calls > 12 {
			return domain.ModelResponse{Content: "完成"}, nil
		}
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: fmt.Sprintf("call_%d", calls), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprint(calls)}}}}, nil
	}}
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: strings.Repeat("資料", 700)}, nil
	}}
	runner := &Runner{Model: model, Tools: tools, Sessions: sessions, ToolCallMode: ToolCallModeNative, SystemPrompt: "system"}
	runner.Context = &ContextManager{Model: model, Sessions: sessions, Logger: logging.Discard(), Config: ContextConfig{MaxHistoryCharacters: 9_000}}
	if _, err := runner.Run(ctx, Input{Session: session, UserInput: longRunRequest}, nil); err != nil {
		t.Fatal(err)
	}
	if summaries == 0 || len(requestPositions(last)) != 1 {
		t.Fatalf("情境沒有壓縮掉原本的要求：%d 次摘要", summaries)
	}
	messages, err := sessions.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(messages, func(message domain.Message) bool { return message.Content == longRunRequest })
	if _, err := sessions.AppendEntry(ctx, session.ID, domain.SessionEntry{Type: domain.SessionEntryMessagesRetracted, Data: map[string]any{"from_message_id": messages[index].ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(ctx, Input{Session: session, UserInput: "改成只檢查第一個檔案"}, nil); err != nil {
		t.Fatal(err)
	}
	if last.UserPrompt != "改成只檢查第一個檔案" || len(requestPositions(last)) != 0 || slices.ContainsFunc(last.History, func(message domain.Message) bool {
		return message.Role != "user" || message.Metadata["internal"] != true
	}) {
		t.Errorf("仍送出被收回的內容：%s", historySummary(last.History))
	}
}
