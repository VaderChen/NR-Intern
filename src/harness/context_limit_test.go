package harness

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 視窗裝不下固定指示時，訊息要說明目前視窗與需要的大小，使用者才知道要調整什麼。
func TestBuildExplainsWindowTooSmallForFixedPrompt(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	manager := &ContextManager{Model: &scriptedModel{}, Sessions: newMemorySessions(session), Capabilities: fixedWindow(4096)}
	_, err := manager.Build(context.Background(), session, strings.Repeat("固定指示", 4000), nil)
	if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "視窗為 4096 tokens") || !strings.Contains(err.Error(), "Context 長度") {
		t.Fatalf("err = %v", err)
	}
}

type fixedWindow int

func (w fixedWindow) Capabilities(string, string) domain.ModelCapabilities {
	return domain.ModelCapabilities{ContextWindow: int(w)}
}

// 本機伺服器在第一次請求才載入模型；同一個 Run 的下一輪就要採用查到的視窗。
func TestRunAdoptsWindowDiscoveredAfterTheFirstRequest(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	catalog := &lateWindow{}
	model := &scriptedModel{responses: []domain.ModelResponse{
		{ToolCalls: []domain.ToolCall{{ID: "a", Name: "file_read", Arguments: map[string]any{"path": "a"}}}},
		{ToolCalls: []domain.ToolCall{{ID: "b", Name: "file_read", Arguments: map[string]any{"path": "b"}}}},
		{Content: "完成"},
	}}
	runner := newTestRunner(newMemorySessions(session), model, &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}})
	runner.Context.Capabilities = catalog
	if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: "讀取"}, nil); err != nil {
		t.Fatal(err)
	}
	if catalog.queries != 2 || catalog.window == 0 {
		t.Fatalf("取得視窗後不應再查：%d 次", catalog.queries)
	}
	compact := func(index int) bool {
		return strings.Contains(fmt.Sprintf("%+v", model.requests[index]), "## 工作流程")
	}
	if !compact(0) || compact(1) {
		t.Fatalf("取得視窗後應改用完整的流程指示：第一輪精簡 %v，第二輪精簡 %v", compact(0), compact(1))
	}
}

type lateWindow struct{ queries, window int }

func (w *lateWindow) Capabilities(string, string) domain.ModelCapabilities {
	return domain.ModelCapabilities{ContextWindow: w.window}
}

func (w *lateWindow) ResolveModelLimits(context.Context, string, string, time.Duration) {
	if w.queries++; w.queries > 1 {
		w.window = 65_536
	}
}

// 過長的工具結果送出前會截短，估算也必須以截短後的內容計算，否則一則結果就會觸發壓縮。
func TestLongToolResultsDoNotTriggerCompaction(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	sessions := newMemorySessions(session)
	for index := range 4 {
		id := fmt.Sprintf("call-%d", index)
		for _, message := range []domain.Message{
			{ID: "a" + id, Role: "assistant", ToolCalls: []domain.ToolCall{{ID: id, Name: "query"}}},
			{ID: "t" + id, Role: "tool", ToolCallID: id, ToolName: "query", Content: strings.Repeat("資料", 100_000)},
		} {
			if _, err := sessions.AppendEntry(context.Background(), session.ID, domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &message}); err != nil {
				t.Fatal(err)
			}
		}
	}
	model := &scriptedModel{}
	manager := &ContextManager{Model: model, Sessions: sessions, Capabilities: fixedWindow(200_000), Config: ContextConfig{MaxHistoryCharacters: 500_000}}
	window, err := manager.Build(context.Background(), session, "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	if window.Compacted || len(model.requests) != 0 || len(window.Messages) != 8 {
		t.Fatalf("不應壓縮：compacted=%v，摘要請求 %d，訊息 %d", window.Compacted, len(model.requests), len(window.Messages))
	}
	if want := manager.counter().EstimateText("system") + manager.counter().EstimateMessages(window.Messages); window.EstimatedTokens != want {
		t.Fatalf("估算 %d，實際送出 %d", window.EstimatedTokens, want)
	}
	for _, message := range window.Messages {
		if message.Role == "tool" && strings.Count(message.Content, "Harness 內部狀態") != 1 {
			t.Fatal("結果應截短一次")
		}
	}
}

// 單一工具結果的上限隨預算縮小；大視窗維持設定值。
func TestToolResultLimitFollowsBudget(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	config := normalizeContextConfig(ContextConfig{})
	for window, want := range map[int]int{16_384: 3_072, 32_768: 14_336, 65_536: 24_000, 1_000_000: 24_000} {
		manager := &ContextManager{Capabilities: fixedWindow(window)}
		budget := manager.budget(config, session)
		if got := manager.fitConfig(context.Background(), session, config, budget).MaxToolResultCharacters; got != want {
			t.Errorf("視窗 %d（預算 %d）的上限 = %d，預期 %d", window, budget, got, want)
		}
	}
	if got := (*ContextManager)(nil).fitConfig(context.Background(), session, config, 0).MaxToolResultCharacters; got != 128 {
		t.Errorf("沒有預算時的下限 = %d", got)
	}
}

type fixedCapabilities domain.ModelCapabilities

func (c fixedCapabilities) Capabilities(string, string) domain.ModelCapabilities {
	return domain.ModelCapabilities(c)
}

// 全域預設為本機模型而訂，官方雲端端點改用較大的預設；任何明確設定都優先。
func TestCloudEndpointHistoryDefault(t *testing.T) {
	for name, tc := range map[string]struct {
		caps         domain.ModelCapabilities
		global, want int
	}{
		"雲端":       {domain.ModelCapabilities{CloudEndpoint: true}, 0, CloudMaxHistoryCharacters},
		"自架":       {domain.ModelCapabilities{}, 0, DefaultMaxHistoryCharacters},
		"Provider": {domain.ModelCapabilities{CloudEndpoint: true, MaxHistoryCharacters: 30_000}, 0, 30_000},
		"全域":       {domain.ModelCapabilities{CloudEndpoint: true}, 40_000, 40_000},
	} {
		manager := &ContextManager{Capabilities: fixedCapabilities(tc.caps), Config: ContextConfig{MaxHistoryCharacters: tc.global}}
		if got := manager.HistoryCharacterLimit(testSession()); got != tc.want {
			t.Errorf("%s：上限 %d，預期 %d", name, got, tc.want)
		}
	}
}

// 別名常對應到有日期的版本；上游回報的名稱不同，不代表換了模型。
func TestProjectionAcceptsResolvedModelName(t *testing.T) {
	const alias, resolved = "model-a", "model-a-2026-01-01"
	session := testSession()
	session.ProviderID, session.Model = "p", alias
	sessions := newMemorySessions(session)
	model := &scriptedModel{responses: []domain.ModelResponse{{ProviderID: "p", Model: resolved, Content: "完成", Usage: domain.Usage{InputTokens: 9_000, OutputTokens: 10}}}}
	runner := newTestRunner(sessions, model, &fakeTools{})
	if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: "開始"}, nil); err != nil {
		t.Fatal(err)
	}
	messages, _ := sessions.ListMessages(context.Background(), session.ID)
	history := sequenced(messages...)
	if last := messages[len(messages)-1]; last.Model != resolved || last.RequestedModel != alias {
		t.Fatalf("紀錄的模型 = %q，要求的模型 = %q", last.Model, last.RequestedModel)
	}
	if input, _ := contextUsageProjection(runner.Context.counter(), session, history, 0); input != 9_000 {
		t.Errorf("沒有採用實測用量：%d", input)
	}
	session.Model = "model-b"
	if input, _ := contextUsageProjection(runner.Context.counter(), session, history, 0); input != 0 {
		t.Errorf("切換模型後仍引用舊用量：%d", input)
	}
}

type contextLimitRejection int

func (e contextLimitRejection) Error() string           { return "request exceeds the available context size" }
func (e contextLimitRejection) ContextWindowLimit() int { return int(e) }

// 每個模型的容量不同；切換後第一次被拒收，同樣要能調整後重送。
func TestContextLimitRecoveryIsPerModel(t *testing.T) {
	selection := &domain.RunModelSelection{}
	model := &scriptedModel{
		errors: []error{contextLimitRejection(32_768), nil, contextLimitRejection(20_000), nil},
		responses: []domain.ModelResponse{
			{}, {ToolCalls: []domain.ToolCall{{ID: "a", Name: "file_read", Arguments: map[string]any{"path": "a"}}}}, {}, {Content: "完成"},
		},
	}
	model.onStream = func(turn int) {
		if turn == 1 {
			selection.Set("b")
		}
	}
	runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}})
	result, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "開始", Model: "a", ModelSelection: selection}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Message.Content != "完成" || len(model.requests) != 4 || model.requests[2].Model != "b" {
		t.Fatalf("回答 = %q，請求 %d 次", result.Message.Content, len(model.requests))
	}
}

// 容量來自拒收紀錄時，新的 Run 開始前要再確認一次。
func TestRunRechecksLearnedWindow(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	for learned, want := range map[bool]int{true: 1, false: 0} {
		capabilities := &learnedWindow{learned: learned}
		(&ContextManager{Capabilities: capabilities}).withKnownLimit(context.Background(), session)
		if capabilities.queries != want {
			t.Errorf("來自拒收 %v：查詢 %d 次，預期 %d", learned, capabilities.queries, want)
		}
	}
}

type learnedWindow struct {
	learned bool
	queries int
}

func (w *learnedWindow) Capabilities(string, string) domain.ModelCapabilities {
	return domain.ModelCapabilities{ContextWindow: 4096, LearnedWindow: w.learned}
}

func (w *learnedWindow) ResolveModelLimits(context.Context, string, string, time.Duration) {
	w.queries++
}
