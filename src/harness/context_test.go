package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRepairToolCallPairsSynthesizesMissingResult(t *testing.T) {
	messages := sequenced(
		domain.Message{Role: "user", Content: "做點事"},
		assistantWithCalls("a1",
			domain.ToolCall{ID: "call_1", Name: "file_read"},
			domain.ToolCall{ID: "call_2", Name: "shell_exec"},
		),
		toolResult("t1", "call_1", "第一個工具的結果"),
	)

	repaired := repairToolCallPairs(messages)

	if got, want := roleSummary(repaired), "user,assistant,tool:call_1,tool:call_2"; got != want {
		t.Fatalf("roles = %q, want %q", got, want)
	}
	synthetic := repaired[3].Message
	if !synthetic.IsError {
		t.Error("synthesized tool result should be marked as an error")
	}
	if synthetic.ToolName != "shell_exec" {
		t.Errorf("tool name = %q, want shell_exec", synthetic.ToolName)
	}
	if !strings.Contains(synthetic.Content, "工具結果未知") || domain.ToolExecutionState(synthetic.Metadata) != domain.ToolOutcomeUnknown {
		t.Errorf("content = %q, want an explicit interruption notice", synthetic.Content)
	}
	if synthetic.Metadata["synthesized"] != true {
		t.Error("synthesized tool result should be traceable through metadata")
	}
}

func TestRepairToolCallPairsDropsUnmatchedToolMessages(t *testing.T) {
	messages := sequenced(
		toolResult("t0", "call_missing", "沒有對應 assistant 的結果"),
		domain.Message{Role: "user", Content: "hi"},
		assistantWithCalls("a1", domain.ToolCall{ID: "call_1", Name: "file_read"}),
		toolResult("t1", "call_1", "ok"),
		toolResult("t2", "call_unknown", "多出來的結果"),
	)

	repaired := repairToolCallPairs(messages)

	if got, want := roleSummary(repaired), "user,assistant,tool:call_1"; got != want {
		t.Fatalf("roles = %q, want %q", got, want)
	}
}

func TestRepairToolCallPairsDeduplicatesResults(t *testing.T) {
	messages := sequenced(
		assistantWithCalls("a1", domain.ToolCall{ID: "call_1", Name: "file_read"}),
		toolResult("t1", "call_1", "第一次"),
		toolResult("t2", "call_1", "重複寫入"),
	)

	repaired := repairToolCallPairs(messages)

	if got, want := roleSummary(repaired), "assistant,tool:call_1"; got != want {
		t.Fatalf("roles = %q, want %q", got, want)
	}
	if repaired[1].Message.Content != "第一次" {
		t.Errorf("content = %q, want the first recorded result", repaired[1].Message.Content)
	}
}

func TestRepairToolCallPairsKeepsValidSequenceUnchanged(t *testing.T) {
	messages := sequenced(
		domain.Message{Role: "user", Content: "hi"},
		assistantWithCalls("a1",
			domain.ToolCall{ID: "call_1", Name: "file_read"},
			domain.ToolCall{ID: "call_2", Name: "file_search"},
		),
		toolResult("t1", "call_1", "one"),
		toolResult("t2", "call_2", "two"),
		domain.Message{Role: "assistant", Content: "完成"},
	)

	repaired := repairToolCallPairs(messages)

	if got, want := roleSummary(repaired), "user,assistant,tool:call_1,tool:call_2,assistant"; got != want {
		t.Fatalf("roles = %q, want %q", got, want)
	}
}

// TestContextBuildRepairsTranscript 是回歸測試：中斷留下的孤兒 tool_call
// 不能被原樣送進模型，否則 Provider 會拒絕整個 session。
func TestContextBuildRepairsTranscript(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	ctx := context.Background()
	appendTestMessage(t, sessions, domain.Message{Role: "user", Content: "hi"})
	appendTestMessage(t, sessions, assistantWithCalls("a1", domain.ToolCall{ID: "call_1", Name: "shell_exec"}))

	manager := &ContextManager{Model: &scriptedModel{}, Sessions: sessions}
	window, err := manager.Build(ctx, session, "system", nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if len(window.Messages) != 3 {
		t.Fatalf("message count = %d, want 3", len(window.Messages))
	}
	last := window.Messages[2]
	if !strings.EqualFold(last.Role, "tool") || last.ToolCallID != "call_1" {
		t.Fatalf("last message = %+v, want a tool result for call_1", last)
	}
}

func TestContextBuildCountsToolSchemas(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	appendTestMessage(t, sessions, domain.Message{Role: "user", Content: "hi"})
	manager := &ContextManager{Model: &scriptedModel{}, Sessions: sessions}

	bare, err := manager.Build(context.Background(), session, "system", nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	withTools, err := manager.Build(context.Background(), session, "system", []domain.ToolDefinition{{
		Name:        "shell_exec",
		Description: "執行 shell 指令",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}},
	}})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if withTools.EstimatedTokens <= bare.EstimatedTokens {
		t.Fatalf("tool schemas were not counted: %d <= %d", withTools.EstimatedTokens, bare.EstimatedTokens)
	}
}

func TestSplitForCompactionKeepsToolResultsWithTheirCall(t *testing.T) {
	messages := sequenced(
		domain.Message{Role: "user", Content: "1"},
		domain.Message{Role: "assistant", Content: "2"},
		assistantWithCalls("a1", domain.ToolCall{ID: "call_1", Name: "file_read"}),
		toolResult("t1", "call_1", "result"),
	)

	older, retained := splitForCompaction(messages, 1)

	if got, want := roleSummary(retained), "assistant,tool:call_1"; got != want {
		t.Fatalf("retained = %q, want %q", got, want)
	}
	if got, want := roleSummary(older), "user,assistant"; got != want {
		t.Fatalf("older = %q, want %q", got, want)
	}
}

func appendTestMessage(t *testing.T, sessions *memorySessions, message domain.Message) {
	t.Helper()
	copyMessage := message
	if _, err := sessions.AppendEntry(context.Background(), sessions.session.ID, domain.SessionEntry{
		Type:    domain.SessionEntryMessage,
		Message: &copyMessage,
	}); err != nil {
		t.Fatalf("append entry: %v", err)
	}
}

// 未宣告容量時，輸入與預留輸出共用保守的規劃視窗。
func TestBudgetFallsBackWhenModelWindowUnknown(t *testing.T) {
	manager := &ContextManager{Capabilities: &fakeCapabilities{}}
	config := normalizeContextConfig(ContextConfig{MaxEstimatedTokens: 32_000})

	if got, want := manager.budget(config, testSession()), 12_288; got != want {
		t.Fatalf("budget = %d, want the configured fallback %d", got, want)
	}
}

func TestDefaultBudgetIs256K(t *testing.T) {
	config := normalizeContextConfig(ContextConfig{})
	if got, want := config.MaxEstimatedTokens, 256*1024; got != want {
		t.Fatalf("default budget = %d, want %d", got, want)
	}
}

func TestBudgetWithoutCapabilityLookupUsesConfig(t *testing.T) {
	manager := &ContextManager{}
	config := normalizeContextConfig(ContextConfig{MaxEstimatedTokens: 32_000})

	if got, want := manager.budget(config, testSession()), 32_000; got != want {
		t.Fatalf("budget = %d, want %d", got, want)
	}
}

// TestBudgetDerivesFromDeclaredContextWindow 是這項修正的重點：
// 預算必須跟著當次實際使用的模型走，而不是綁在單一全域設定值。
func TestBudgetDerivesFromDeclaredContextWindow(t *testing.T) {
	manager := &ContextManager{Capabilities: &fakeCapabilities{capabilities: domain.ModelCapabilities{
		ContextWindow:   128_000,
		MaxOutputTokens: 16_384,
	}}}
	config := normalizeContextConfig(ContextConfig{MaxEstimatedTokens: 32_000})

	if got, want := manager.budget(config, testSession()), 128_000-16_384; got != want {
		t.Fatalf("budget = %d, want %d", got, want)
	}
}

func TestBudgetUsesReservedOutputWhenModelDeclaresNoOutputLimit(t *testing.T) {
	manager := &ContextManager{Capabilities: &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 32_768}}}
	config := normalizeContextConfig(ContextConfig{MaxEstimatedTokens: 32_000, ReservedOutputTokens: 8_000})

	if got, want := manager.budget(config, testSession()), 32_768-8_000; got != want {
		t.Fatalf("budget = %d, want %d", got, want)
	}
}

func TestBudgetNeverInventsCapacityForTinyContextWindows(t *testing.T) {
	manager := &ContextManager{Config: ContextConfig{ReservedOutputTokens: 4096}, Capabilities: &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 4_096}}}
	config := normalizeContextConfig(ContextConfig{MaxEstimatedTokens: 32_000})

	if got := manager.budget(config, testSession()); got != 0 {
		t.Fatalf("budget = %d, want 0 because output reserve consumes the whole model window", got)
	}
}

func TestBudgetAsksForTheSessionProviderAndModel(t *testing.T) {
	lookup := &fakeCapabilities{}
	manager := &ContextManager{Capabilities: lookup}
	session := testSession()
	session.ProviderID = "local"
	session.Model = "qwen"

	manager.budget(normalizeContextConfig(ContextConfig{}), session)

	if len(lookup.asked) != 1 || lookup.asked[0] != "local/qwen" {
		t.Fatalf("asked = %v, want the session provider and model", lookup.asked)
	}
}

// TestContextBuildReadsOnlyAfterTheCompactionPoint 保護 O(N²) 修正：
// 已經被摘要涵蓋的 entry 不應該每個 turn 重新讀出來。
func TestContextBuildReadsOnlyAfterTheCompactionPoint(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	ctx := context.Background()
	appendTestMessage(t, sessions, domain.Message{Role: "user", Content: "很早以前的訊息"})
	compaction, err := sessions.AppendEntry(ctx, session.ID, domain.SessionEntry{
		Type: domain.SessionEntryCompaction,
		Data: map[string]any{"summary": "先前的摘要", "through_sequence": int64(1)},
	})
	if err != nil {
		t.Fatalf("AppendEntry: %v", err)
	}
	appendTestMessage(t, sessions, domain.Message{Role: "user", Content: "摘要之後的訊息"})

	manager := &ContextManager{Model: &scriptedModel{}, Sessions: sessions}
	window, err := manager.Build(ctx, session, "system", nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if compaction.Sequence == 0 {
		t.Fatal("compaction entry was not sequenced")
	}
	if len(window.Messages) != 1 || window.Messages[0].Content != "摘要之後的訊息" {
		t.Fatalf("messages = %+v, want only the message after the compaction point", window.Messages)
	}
	if !strings.Contains(window.SystemPrompt, "先前的摘要") {
		t.Error("the compaction summary must be carried into the system prompt")
	}
}

func TestSummaryUsesConfiguredProviderAndModelOverride(t *testing.T) {
	session := testSession()
	session.ProviderID = "expensive"
	session.Model = "large-model"
	model := &scriptedModel{responses: []domain.ModelResponse{{Content: "摘要完成"}}}
	manager := &ContextManager{Model: model, Sessions: newMemorySessions(session)}
	config := normalizeContextConfig(ContextConfig{SummaryProviderID: "cheap", SummaryModel: "small-model"})

	if _, err := manager.summarize(context.Background(), session, "", sequenced(
		domain.Message{Role: "user", Content: "需要摘要的內容"},
	), config); err != nil {
		t.Fatalf("summarize: %v", err)
	}
	request := model.lastRequest()
	if request.ProviderID != "cheap" || request.Model != "small-model" {
		t.Fatalf("summary route = %s/%s, want cheap/small-model", request.ProviderID, request.Model)
	}
}

func TestSummaryFallsBackToActiveSessionProvider(t *testing.T) {
	session := testSession()
	session.ProviderID = "active"
	session.Model = "active-model"
	model := &scriptedModel{
		responses: []domain.ModelResponse{{}, {Content: "使用目前 Session 完成摘要"}},
		errors:    []error{errors.New("configured summary provider returned 401"), nil},
	}
	manager := &ContextManager{Model: model, Sessions: newMemorySessions(session)}
	config := normalizeContextConfig(ContextConfig{SummaryProviderID: "missing-key", SummaryModel: "summary-model"})

	summary, err := manager.summarize(context.Background(), session, "", sequenced(
		domain.Message{Role: "tool", ToolName: "directory_list", Content: `{"entries":["go.mod"]}`},
	), config)
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if summary != "使用目前 Session 完成摘要" {
		t.Fatalf("summary = %q", summary)
	}
	if len(model.requests) != 2 {
		t.Fatalf("requests = %d, want configured route plus active Session fallback", len(model.requests))
	}
	if got := model.requests[1]; got.ProviderID != "active" || got.Model != "active-model" {
		t.Fatalf("fallback route = %s/%s, want active/active-model", got.ProviderID, got.Model)
	}
}

func TestSummaryUsesDeterministicFallbackWhenAllProvidersFail(t *testing.T) {
	session := testSession()
	session.ProviderID = "active"
	session.Model = "active-model"
	model := &scriptedModel{
		responses: []domain.ModelResponse{{}, {}},
		errors:    []error{errors.New("summary provider unavailable"), errors.New("session provider unavailable")},
	}
	manager := &ContextManager{Model: model, Sessions: newMemorySessions(session)}
	config := normalizeContextConfig(ContextConfig{SummaryProviderID: "summary", SummaryModel: "summary-model"})

	summary, err := manager.summarize(context.Background(), session, "", sequenced(
		domain.Message{Role: "user", Content: "請確認 go.mod"},
		domain.Message{Role: "tool", ToolName: "directory_list", Content: `{"entries":["go.mod"]}`},
	), config)
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if !strings.Contains(summary, "請確認 go.mod") || !strings.Contains(summary, "go.mod") {
		t.Fatalf("deterministic summary lost task evidence: %s", summary)
	}
}

// TestSoftCompactionStartsBeforeHardBudget 驗證 90% soft limit 具有實際效果：
// context 尚未超過硬上限時就先產生摘要。
func TestSoftCompactionStartsBeforeHardBudget(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	appendTestMessage(t, sessions, domain.Message{Role: "user", Content: strings.Repeat("中", 100)})
	appendTestMessage(t, sessions, domain.Message{Role: "assistant", Content: strings.Repeat("文", 100)})
	model := &scriptedModel{responses: []domain.ModelResponse{{Content: "背景摘要"}}}
	manager := &ContextManager{
		Model: model, Sessions: sessions,
		Config: ContextConfig{MaxEstimatedTokens: 220, RetainMessages: 1},
	}

	started := false
	window, err := manager.BuildObserved(context.Background(), session, "system", nil, func(status ContextCompactionStatus) error {
		started = true
		if status.TriggerRatio != softCompactionRatio {
			t.Fatalf("trigger ratio = %v, want %v", status.TriggerRatio, softCompactionRatio)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("BuildObserved: %v", err)
	}
	if !started || !window.Compacted {
		t.Fatal("context above 90% was not compacted before the hard limit")
	}
	entry, err := sessions.LatestEntryOfType(context.Background(), session.ID, domain.SessionEntryCompaction)
	if err != nil || entry.Data["summary"] != "背景摘要" || entry.Data["reason"] != "context_budget" {
		t.Fatalf("compaction entry = %+v, err = %v", entry, err)
	}
}

func TestCompactionUsesLatestProviderInputUsage(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	appendTestMessage(t, sessions, domain.Message{Role: "user", Content: "較早訊息"})
	appendTestMessage(t, sessions, domain.Message{
		Role:    "assistant",
		Content: "最近回答",
		Usage:   &domain.Usage{InputTokens: 920},
	})
	manager := &ContextManager{
		Model:    &scriptedModel{responses: []domain.ModelResponse{{Content: "依實際用量壓縮"}}},
		Sessions: sessions,
		Config:   ContextConfig{MaxEstimatedTokens: 1_000, RetainMessages: 1},
	}

	started := false
	window, err := manager.BuildObserved(context.Background(), session, "system", nil, func(status ContextCompactionStatus) error {
		started = true
		if status.ReportedInputTokens != 920 || status.TriggerTokens != 920 {
			t.Fatalf("status = %+v, want reported/trigger tokens 920", status)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("BuildObserved: %v", err)
	}
	if !started || !window.Compacted {
		t.Fatal("provider-reported input above 90% did not trigger compaction")
	}
}

// 組合 prompt 之前的最後一道檢查：壓縮沒把歷史降下來時，仍然不能把超量的
// 內容送出去。這裡刻意繞過壓縮（沒有 Context.Model 可做摘要）驗證守門本身。
func TestEnforceHistoryCharacterLimitTrimsOldestFirst(t *testing.T) {
	runner := &Runner{Context: &ContextManager{Config: ContextConfig{MaxHistoryCharacters: 1_000}}}
	messages := []domain.Message{}
	for index := 0; index < 20; index++ {
		messages = append(messages, domain.Message{
			ID:      fmt.Sprintf("msg_%02d", index),
			Role:    map[bool]string{true: "user", false: "assistant"}[index%2 == 0],
			Content: strings.Repeat("a", 200),
		})
	}

	trimmed := runner.enforceHistoryCharacterLimit(messages, logging.Discard(), 1)

	if got := historyCharacters(trimmed); got > 1_000 {
		t.Fatalf("history stayed at %d characters, over the %d limit", got, 1_000)
	}
	if len(trimmed) == 0 {
		t.Fatal("the guard must keep at least the most recent message")
	}
	// 保留的必須是最新的那幾則。
	if trimmed[len(trimmed)-1].ID != "msg_19" {
		t.Fatalf("the newest message was dropped: %s", trimmed[len(trimmed)-1].ID)
	}
}

// 正常情況下這道檢查什麼都不做。
func TestEnforceHistoryCharacterLimitLeavesNormalHistoryAlone(t *testing.T) {
	runner := &Runner{Context: &ContextManager{Config: ContextConfig{MaxHistoryCharacters: 60_000}}}
	messages := []domain.Message{
		{ID: "msg_1", Role: "user", Content: "查一下製令"},
		{ID: "msg_2", Role: "assistant", Content: "共有 42 筆。"},
	}
	if got := runner.enforceHistoryCharacterLimit(messages, logging.Discard(), 1); len(got) != len(messages) {
		t.Fatalf("normal history was trimmed: %d of %d messages kept", len(got), len(messages))
	}
}

// Provider 宣告了自己的歷史字元上限就以它為準。
//
// 全域預設是為本機模型的 prefill 時間訂的：262K 視窗的雲端 Provider 沿用它，
// 會在約 25% 使用率就被字元閘門壓縮，而使用者從介面完全看不出原因。
func TestMaxHistoryCharactersPrefersProviderDeclaration(t *testing.T) {
	config := normalizeContextConfig(ContextConfig{MaxHistoryCharacters: 60_000})

	declared := &ContextManager{Capabilities: &fakeCapabilities{
		capabilities: domain.ModelCapabilities{MaxHistoryCharacters: 400_000},
	}}
	if got := declared.maxHistoryCharacters(config, testSession()); got != 400_000 {
		t.Fatalf("Provider 宣告值應優先，得到 %d", got)
	}

	// 沒宣告（0）就沿用全域，維持既有行為。
	silent := &ContextManager{Capabilities: &fakeCapabilities{}}
	if got := silent.maxHistoryCharacters(config, testSession()); got != 60_000 {
		t.Fatalf("未宣告時應沿用全域值，得到 %d", got)
	}

	// 沒有能力來源時也要有可用的值，不能回 0——0 會讓每一輪都判定超標。
	none := &ContextManager{}
	if got := none.maxHistoryCharacters(config, testSession()); got != 60_000 {
		t.Fatalf("沒有能力來源時應沿用全域值，得到 %d", got)
	}
}

func TestProjectionIncludesNewToolResultsOnlyForMatchingModel(t *testing.T) {
	manager := &ContextManager{}
	session := domain.Session{ProviderID: "p", Model: "m"}
	items := []sequencedMessage{{Sequence: 1, Message: domain.Message{Role: "assistant", ProviderID: "p", Model: "m", Usage: &domain.Usage{InputTokens: 9642, OutputTokens: 6742}}}, {Sequence: 2, Message: domain.Message{Role: "tool", Content: strings.Repeat("工作結果", 500)}}}
	input, projected := contextUsageProjection(manager.counter(), session, items, 0)
	if input != 9642 || projected <= input || projected >= 16384 {
		t.Fatalf("輸入 %d，含新增工具結果的估算 %d", input, projected)
	}
	session.Model = "other"
	if _, projected = contextUsageProjection(manager.counter(), session, items, 0); projected != 0 {
		t.Fatal("切換模型後引用舊用量")
	}
}

// 被壓縮的歷史多半停在模型的回答；摘要請求仍要以使用者訊息結尾，否則有些伺服器會接著寫那則回答。
func TestSummaryRequestStartsAndEndsWithUserMessage(t *testing.T) {
	question, answer := domain.Message{Role: "user", Content: "提問"}, domain.Message{Role: "assistant", Content: "回答"}
	// 前一次壓縮後，保留的歷史可能從模型回覆開始。
	for name, test := range map[string]struct {
		history []domain.Message
		want    int
	}{
		"從提問開始": {[]domain.Message{question, answer}, 2},
		"從回覆開始": {[]domain.Message{answer, question, answer}, 4},
	} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{responses: []domain.ModelResponse{{Content: "摘要"}}}
			manager := &ContextManager{Model: model}
			if _, err := manager.summarize(context.Background(), testSession(), "", sequenced(test.history...), normalizeContextConfig(ContextConfig{})); err != nil {
				t.Fatal(err)
			}
			request := model.lastRequest()
			if len(request.History) != test.want || request.History[0].Role != "user" || request.UserPrompt == "" {
				t.Fatalf("摘要請求 = %+v", request)
			}
		})
	}
}

// 上游執行網路搜尋時，輸入量是多次推論的合計；上下文長度以請求本身為準，再加上保存的搜尋結果。
func TestContextUsageIgnoresRepeatedSearchInput(t *testing.T) {
	counter := (&ContextManager{}).counter()
	session := domain.Session{ProviderID: "p", Model: "m"}
	reply := domain.Message{Role: "assistant", Content: "結論", ProviderID: "p", Model: "m", Usage: &domain.Usage{InputTokens: 90_000, OutputTokens: 50},
		Continuation: &domain.ModelContinuation{Items: []json.RawMessage{json.RawMessage(`"` + strings.Repeat("e", 8_000) + `"`)}}}
	history := []sequencedMessage{{Sequence: 1, Message: domain.Message{Role: "user", Content: "問題"}}, {Sequence: 2, Message: reply}}
	if input, projected := contextUsageProjection(counter, session, history, 0); input != 90_000 || projected != 90_050 {
		t.Fatalf("沒有搜尋時：%d %d", input, projected)
	}
	reply.Usage.RequestTokens, reply.Usage.WebSearches = 20_000, 3
	estimated := counter.EstimateMessages([]domain.Message{reply})
	if input, projected := contextUsageProjection(counter, session, history, 0); input != 20_000 || projected != 20_000+estimated || estimated < 1_000 {
		t.Fatalf("使用搜尋時：%d %d（回覆估計 %d）", input, projected, estimated)
	}
}
