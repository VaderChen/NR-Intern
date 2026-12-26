package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// subtaskModel 以對話中是否帶有子任務的指示區分主要對話與子任務。
type subtaskModel struct {
	mu       sync.Mutex
	main     []domain.ModelRequest
	children map[string][]domain.ModelRequest
	// plan 是主要對話每一輪的呼叫；用完後直接回答。
	plan [][]domain.ToolCall
	// child 決定子任務第 turn 輪的回應。
	child func(ctx context.Context, task string, turn int) (domain.ModelResponse, error)
}

func (m *subtaskModel) Stream(ctx context.Context, request domain.ModelRequest, _ ports.ModelEventSink) (domain.ModelResponse, error) {
	usage := domain.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 40, WebSearches: 2}
	m.mu.Lock()
	if !strings.Contains(request.SystemPrompt, subtaskRules) {
		turn := len(m.main)
		m.main = append(m.main, request)
		m.mu.Unlock()
		if turn < len(m.plan) {
			return domain.ModelResponse{ToolCalls: m.plan[turn], Usage: usage, StopReason: "tool_calls"}, nil
		}
		return domain.ModelResponse{Content: "全部完成", Usage: usage, StopReason: "stop"}, nil
	}
	task := request.UserPrompt
	for _, message := range request.History {
		if message.Role == "user" {
			task = message.Content
			break
		}
	}
	if m.children == nil {
		m.children = map[string][]domain.ModelRequest{}
	}
	turn := len(m.children[task])
	m.children[task] = append(m.children[task], request)
	m.mu.Unlock()
	response, err := m.child(ctx, task, turn)
	response.Usage = usage
	return response, err
}

func readOnlyTool(name, category string) domain.ToolDefinition {
	return domain.ToolDefinition{Name: name, Category: category, ReadOnly: true, Description: name,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}}
}

func subtaskCatalog() []domain.ToolDefinition {
	write := readOnlyTool("file_write", "files")
	write.ReadOnly = false
	shell := readOnlyTool(systemShellToolName, "shell")
	shell.ReadOnly = false
	mcpWrite := readOnlyTool("mcp__erp__update", "mcp")
	mcpWrite.ReadOnly = false
	return []domain.ToolDefinition{
		readOnlyTool("ask_user", "interaction"), readOnlyTool("file_read", "files"), write, readOnlyTool("mcp__erp__query", "mcp"),
		mcpWrite, readOnlyTool("plan_get", "planning"), shell, readOnlyTool(domain.ToolResultReadName, "context"), readOnlyTool("wait_for", "wait"),
	}
}

func subtaskCall(id, task string) domain.ToolCall {
	return domain.ToolCall{ID: id, Name: subtaskToolName, Arguments: map[string]any{"task": task}}
}

func readCall(id, path string) domain.ModelResponse {
	return domain.ModelResponse{StopReason: "tool_calls", ToolCalls: []domain.ToolCall{{ID: id, Name: "file_read", Arguments: map[string]any{"path": path}}}}
}

func answer(text string) domain.ModelResponse {
	return domain.ModelResponse{Content: text, StopReason: "stop"}
}

type subtaskFixture struct {
	runner   *Runner
	sessions *memorySessions
	model    *subtaskModel
	mu       sync.Mutex
	executed []string
	events   []domain.EngineEvent
}

func newSubtaskFixture(model *subtaskModel) *subtaskFixture {
	session := testSession()
	session.ProviderID, session.Model = "local", "test"
	f := &subtaskFixture{model: model, sessions: newMemorySessions(session)}
	runtime := &fakeTools{definitions: subtaskCatalog(), execute: func(_ context.Context, session domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.executed = append(f.executed, session.ID+" "+call.Name)
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "機密內容 " + call.ID}, nil
	}}
	f.runner = &Runner{Model: model, Tools: runtime, Sessions: f.sessions, Subtasks: true, SystemPrompt: "主要指示",
		Context: &ContextManager{Model: model, Sessions: f.sessions, Config: ContextConfig{MaxEstimatedTokens: 100_000}}}
	return f
}

func (f *subtaskFixture) run(ctx context.Context) (domain.RunResult, error) {
	session, _ := f.sessions.Get(ctx, "session_test")
	return f.runner.Run(ctx, Input{Session: session, UserInput: "請查明", ProviderID: "local", Model: "test"}, func(event domain.EngineEvent) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event)
		return nil
	})
}

func (f *subtaskFixture) results(t *testing.T) []domain.Message {
	t.Helper()
	messages, err := f.sessions.ListMessages(context.Background(), "session_test")
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(messages, func(message domain.Message) bool { return message.Role != "tool" })
}

func toolNames(definitions []domain.ToolDefinition) []string {
	names := []string{}
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}

// 主要對話只取得結論；查閱的內容、子任務的訊息都不進入它的紀錄與請求。
func TestSubtaskReturnsOnlyTheConclusion(t *testing.T) {
	model := &subtaskModel{plan: [][]domain.ToolCall{{subtaskCall("c1", "查 A 的實作")}}, child: func(_ context.Context, _ string, turn int) (domain.ModelResponse, error) {
		if turn == 0 {
			return readCall("r1", "a.go"), nil
		}
		return answer("結論：在 a.go:10"), nil
	}}
	f := newSubtaskFixture(model)
	result, err := f.run(context.Background())
	if err != nil || result.Message.Content != "全部完成" {
		t.Fatalf("%+v %v", result.Message, err)
	}
	results := f.results(t)
	if len(results) != 1 || results[0].Content != "結論：在 a.go:10" {
		t.Fatalf("工具結果 = %+v", results)
	}
	for _, request := range model.main {
		for _, message := range request.History {
			if strings.Contains(message.Content, "機密內容") {
				t.Errorf("查閱的內容進入主要對話：%q", message.Content)
			}
		}
	}
	// 工具以主要對話的身分執行，工作目錄與權限才會相同。
	if !slices.Equal(f.executed, []string{"session_test file_read"}) {
		t.Errorf("執行的工具 = %v", f.executed)
	}
	requests := model.children["查 A 的實作"]
	if len(requests) != 2 || requests[0].SessionID == "session_test" || !strings.HasPrefix(requests[0].SystemPrompt, "主要指示") {
		t.Fatalf("子任務的請求 = %+v", requests)
	}
	if len(requests[0].History) != 0 || requests[0].UserPrompt != "查 A 的實作" {
		t.Errorf("子任務看得到主要對話：%+v %q", requests[0].History, requests[0].UserPrompt)
	}
	// 主要工作的用量包含子任務：兩邊各兩次請求。
	if result.Usage.InputTokens != 400 || result.Usage.CacheReadTokens != 160 || len(result.Usage.ByModel) != 1 || result.Usage.ByModel[0].InputTokens != 400 ||
		result.Usage.WebSearches != 8 || result.Usage.ByModel[0].WebSearches != 8 {
		t.Errorf("用量 = %+v", result.Usage)
	}
	progress := 0
	for _, event := range f.events {
		if event.Type == "tool.execution.update" {
			progress++
			if text := fmt.Sprint(event.Payload); !strings.Contains(text, "file_read a.go") || strings.Contains(text, "機密內容") {
				t.Errorf("進度 = %s", text)
			}
		}
		if text := fmt.Sprint(event.Payload); strings.Contains(text, ".subtask") {
			t.Errorf("子任務的事件外洩到主要對話：%s %s", event.Type, text)
		}
	}
	if progress != 1 {
		t.Errorf("進度回報 %d 次", progress)
	}
}

// 子任務只看得到、也只能執行唯讀的查閱工具；模型硬要呼叫其他工具時不會送到工具端。
func TestSubtaskCanOnlyRead(t *testing.T) {
	forbidden := []string{"file_write", systemShellToolName, "ask_user", "wait_for", "plan_get", "mcp__erp__update", subtaskToolName}
	model := &subtaskModel{plan: [][]domain.ToolCall{{subtaskCall("c1", "查")}}, child: func(_ context.Context, _ string, turn int) (domain.ModelResponse, error) {
		if turn < len(forbidden) {
			return domain.ModelResponse{StopReason: "tool_calls", ToolCalls: []domain.ToolCall{{ID: fmt.Sprint("x", turn), Name: forbidden[turn], Arguments: map[string]any{"path": "a", "task": "再查", "command": "rm"}}}}, nil
		}
		return answer("沒有查到"), nil
	}}
	f := newSubtaskFixture(model)
	if _, err := f.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.executed) != 0 {
		t.Errorf("執行了 %v", f.executed)
	}
	requests := model.children["查"]
	if len(model.children) != 1 || len(requests) == 0 {
		t.Fatalf("子任務 = %v", model.children)
	}
	if names := toolNames(requests[0].Tools); !slices.Equal(names, []string{"file_read", "mcp__erp__query", domain.ToolResultReadName}) {
		t.Errorf("子任務的工具 = %v", names)
	}
	// 迴圈之外的最後一道確認。
	tools := &subtaskTools{parent: f.runner.Tools, session: testSession()}
	for _, name := range forbidden {
		result, err := tools.Execute(context.Background(), domain.Session{}, domain.ToolCall{ID: "x", Name: name}, nil)
		if err != nil || !result.IsError || result.Details["execution_state"] != domain.ToolNotDispatched {
			t.Errorf("%s：%+v %v", name, result, err)
		}
	}
	if len(f.executed) != 0 {
		t.Errorf("執行了 %v", f.executed)
	}
}

// 同一輪的多個子任務同時進行，但不超過上限；各自的用量都計入主要工作。
func TestSubtasksRunConcurrentlyWithinTheLimit(t *testing.T) {
	var mu sync.Mutex
	active, peak := 0, 0
	reached := make(chan struct{})
	model := &subtaskModel{child: func(ctx context.Context, task string, _ int) (domain.ModelResponse, error) {
		mu.Lock()
		active++
		peak = max(peak, active)
		if active == maxParallelSubtasks {
			select {
			case <-reached:
			default:
				close(reached)
			}
		}
		mu.Unlock()
		select {
		case <-reached:
		case <-time.After(5 * time.Second):
			t.Error("子任務沒有同時進行")
		}
		time.Sleep(10 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return answer("結論 " + task), nil
	}}
	calls := []domain.ToolCall{}
	for index := range 7 {
		calls = append(calls, subtaskCall(fmt.Sprint("c", index), fmt.Sprint("查 ", index)))
	}
	model.plan = [][]domain.ToolCall{calls}
	f := newSubtaskFixture(model)
	result, err := f.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if peak != 3 {
		t.Errorf("同時進行 %d 個", peak)
	}
	for index, message := range f.results(t) {
		if message.Content != fmt.Sprint("結論 查 ", index) {
			t.Errorf("第 %d 個結果 = %q", index, message.Content)
		}
	}
	if result.Usage.InputTokens != 900 {
		t.Errorf("用量 = %+v", result.Usage)
	}
}

// 失敗、額度用盡與沒有內容都要如實回報為失敗，主要工作可以繼續。
func TestSubtaskFailuresAreReported(t *testing.T) {
	for name, test := range map[string]struct {
		call  domain.ToolCall
		child func(context.Context, string, int) (domain.ModelResponse, error)
		want  string
		state string
	}{
		"上游錯誤": {subtaskCall("c1", "查"), func(context.Context, string, int) (domain.ModelResponse, error) {
			return domain.ModelResponse{}, errors.New("連線中斷")
		}, "連線中斷", domain.ToolFailed},
		"沒有說明": {subtaskCall("c1", "  "), nil, "需要 task", domain.ToolNotDispatched},
		"說明過長": {subtaskCall("c1", strings.Repeat("長", maxSubtaskInput+1)), nil, "上限", domain.ToolNotDispatched},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSubtaskFixture(&subtaskModel{plan: [][]domain.ToolCall{{test.call}}, child: test.child})
			result, err := f.run(context.Background())
			if err != nil || result.Message.Content != "全部完成" {
				t.Fatalf("%+v %v", result.Message, err)
			}
			results := f.results(t)
			if len(results) != 1 || !results[0].IsError || !strings.Contains(results[0].Content, test.want) {
				t.Fatalf("%+v", results)
			}
			if state := domain.ToolExecutionState(results[0].Metadata); state != test.state && state != "" {
				t.Errorf("狀態 = %q", state)
			}
		})
	}
}

// 一直查下去的子任務會在回合上限之前被要求交出結論。
func TestSubtaskIsAskedToConclude(t *testing.T) {
	model := &subtaskModel{plan: [][]domain.ToolCall{{subtaskCall("c1", "查")}}}
	model.child = func(_ context.Context, task string, turn int) (domain.ModelResponse, error) {
		model.mu.Lock()
		offered := len(model.children[task][turn].Tools)
		model.mu.Unlock()
		if offered == 0 {
			return answer("目前的結論"), nil
		}
		return readCall(fmt.Sprint("r", turn), fmt.Sprintf("%d.go", turn)), nil
	}
	f := newSubtaskFixture(model)
	f.runner.Budget.MaxTurns = 8
	if _, err := f.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if results := f.results(t); len(results) != 1 || results[0].IsError || results[0].Content != "目前的結論" {
		t.Errorf("%+v", results)
	}
	if turns := len(model.children["查"]); turns > 8 {
		t.Errorf("進行了 %d 回合", turns)
	}
}

// 子任務分得剩餘額度的一部分，用掉的部分從主要工作扣除。
func TestSubtasksShareTheRunBudget(t *testing.T) {
	model := &subtaskModel{plan: [][]domain.ToolCall{{subtaskCall("c1", "查")}}, child: func(_ context.Context, _ string, turn int) (domain.ModelResponse, error) {
		return readCall(fmt.Sprint("r", turn), fmt.Sprintf("%d.go", turn)), nil
	}}
	f := newSubtaskFixture(model)
	f.runner.Budget.MaxToolCalls = 12
	if _, err := f.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if limit := (12 - 1) / maxParallelSubtasks; len(f.executed) != limit {
		t.Errorf("子任務執行了 %d 次工具，額度為 %d", len(f.executed), limit)
	}
	if results := f.results(t); len(results) != 1 || !results[0].IsError || !strings.Contains(results[0].Content, domain.RunBudgetResourceToolCalls) {
		t.Errorf("%+v", results)
	}
	// 分到的額度先保留，排隊的子任務不會重複分到；結束後歸還沒有用完的部分。
	tracked := newRunBudgetTracker(domain.RunBudget{MaxTokens: 1_000, MaxToolCalls: 90}, time.Now())
	tracked.tokens = 100
	shared, granted := &subtaskState{}, domain.RunBudget{}
	for index := range 6 {
		child, _ := f.runner.newSubtask(context.WithValue(context.Background(), runBudgetContextKey{}, tracked), testSession(), shared, 0, "查")
		if index == 0 && (child.Budget.MaxTokens != 300 || child.Budget.MaxToolCalls != 30) {
			t.Errorf("第一個子任務的額度 = %+v", child.Budget)
		}
		granted.MaxTokens += child.Budget.MaxTokens
		granted.MaxToolCalls += child.Budget.MaxToolCalls
	}
	if granted.MaxTokens > 900 || granted.MaxToolCalls > 90 {
		t.Errorf("合計分出 %+v", granted)
	}
	shared.release(granted)
	if shared.reserved != (domain.RunBudget{}) {
		t.Errorf("歸還後仍保留 %+v", shared.reserved)
	}
	running := context.WithValue(context.Background(), runBudgetContextKey{}, tracked)
	running, live := f.runner.withSubtasks(running)
	if result, err := f.runner.toolRuntime(running, subtaskToolName).Execute(running, testSession(), subtaskCall("c1", "查"), nil); err != nil || len(result.Details) == 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if live.reserved != (domain.RunBudget{}) {
		t.Errorf("結束後仍保留 %+v", live.reserved)
	}
	state := &subtaskState{}
	state.settle(&domain.RunUsage{TotalTokens: 50, ByModel: []domain.RunUsage{{ProviderID: "a", Model: "b", InputTokens: 50}}}, 3)
	tracker := newRunBudgetTracker(domain.RunBudget{}, time.Now())
	tracker.absorb(state)
	tracker.absorb(state)
	if tracker.tokens != 50 || tracker.toolCalls != 3 || len(tracker.byModel) != 1 {
		t.Errorf("計入 %+v", tracker)
	}
}

// 取消主要工作時，進行中與排隊中的子任務都要停止。
func TestCancellingTheRunStopsSubtasks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 10)
	model := &subtaskModel{child: func(ctx context.Context, _ string, _ int) (domain.ModelResponse, error) {
		started <- struct{}{}
		<-ctx.Done()
		return domain.ModelResponse{}, ctx.Err()
	}}
	model.plan = [][]domain.ToolCall{{subtaskCall("c1", "1"), subtaskCall("c2", "2"), subtaskCall("c3", "3"), subtaskCall("c4", "4")}}
	f := newSubtaskFixture(model)
	go func() {
		for range maxParallelSubtasks {
			<-started
		}
		cancel()
	}()
	done := make(chan error, 1)
	go func() { _, err := f.run(ctx); done <- err }()
	select {
	case err := <-done:
		// 取消時第四個呼叫可能還沒開始或正在排隊，兩種情況回傳的錯誤不同；應用層都視為已取消。
		if !errors.Is(err, domain.ErrCanceled) && !errors.Is(err, context.Canceled) {
			t.Errorf("錯誤 = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消後沒有停止")
	}
	if len(model.children) != maxParallelSubtasks {
		t.Errorf("開始了 %d 個", len(model.children))
	}
}

// 預設不提供；沒有可用的查閱工具時也不提供。目錄順序固定，切換只影響之後的 Run。
func TestSubtaskToolIsOffered(t *testing.T) {
	f := newSubtaskFixture(&subtaskModel{})
	names := func(ctx context.Context) []string {
		definitions, err := f.runner.toolDefinitions(ctx, testSession())
		if err != nil {
			t.Fatal(err)
		}
		return toolNames(definitions)
	}
	if got := names(context.Background()); !slices.Contains(got, subtaskToolName) || !slices.IsSorted(got) {
		t.Errorf("目錄 = %v", got)
	}
	ctx, _ := f.runner.withSubtasks(context.Background())
	f.runner.SetSubtasks(false)
	if got := names(ctx); !slices.Contains(got, subtaskToolName) {
		t.Errorf("已開始的 Run 不應改變：%v", got)
	}
	if got := names(context.Background()); slices.Contains(got, subtaskToolName) {
		t.Errorf("關閉後 = %v", got)
	}
	f.runner.SetSubtasks(true)
	// 工具很多時仍固定留在目錄裡，提示開頭才不會隨需求改變。
	many := subtaskCatalog()
	for index := range 40 {
		many = append(many, readOnlyTool(fmt.Sprintf("mcp__other__t%02d", index), "mcp"))
	}
	many = slices.Grow(many, 8)
	f.runner.Tools = &fakeTools{definitions: many}
	original := toolNames(many)
	definitions, err := f.runner.toolDefinitions(context.Background(), testSession())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(many), original) {
		t.Error("改到工具端共用的目錄")
	}
	if retriever := newToolRetriever(definitions, "你好", true); !retriever.enabled() || !slices.Contains(toolNames(retriever.stage(definitions)), subtaskToolName) {
		t.Error("檢索後沒有子任務工具")
	}
	f.runner.Tools = &fakeTools{definitions: []domain.ToolDefinition{readOnlyTool("wait_for", "wait")}}
	if got := names(context.Background()); slices.Contains(got, subtaskToolName) {
		t.Errorf("沒有查閱工具時 = %v", got)
	}
}

// 子任務各步的請求只在尾端增加內容，不同子任務的開頭相同，上游快取才能重用。
func TestSubtaskRequestsShareAPrefix(t *testing.T) {
	model := &subtaskModel{plan: [][]domain.ToolCall{{subtaskCall("c1", "查 A"), subtaskCall("c2", "查 B")}}, child: func(_ context.Context, _ string, turn int) (domain.ModelResponse, error) {
		if turn < 3 {
			return readCall(fmt.Sprint("r", turn), fmt.Sprintf("%d.go", turn)), nil
		}
		return answer("結論"), nil
	}}
	f := newSubtaskFixture(model)
	if _, err := f.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	a, b := model.children["查 A"], model.children["查 B"]
	if len(a) != 4 || len(b) != 4 {
		t.Fatalf("回合數 %d、%d", len(a), len(b))
	}
	if a[0].SystemPrompt != b[0].SystemPrompt || !slices.Equal(toolNames(a[0].Tools), toolNames(b[0].Tools)) {
		t.Error("不同子任務的開頭不同")
	}
	for index := 1; index < len(a); index++ {
		if a[index].SystemPrompt != a[0].SystemPrompt || len(a[index].Tools) != len(a[0].Tools) {
			t.Errorf("第 %d 輪的開頭改變", index)
		}
		for position, message := range a[index-1].History {
			if next := a[index].History[position]; next.Role != message.Role || next.Content != message.Content {
				t.Errorf("第 %d 輪改寫了第 %d 則訊息：%q → %q", index, position, message.Content, next.Content)
			}
		}
	}
}

// 工具收到的對話紀錄是子任務自己的，才能續讀子任務中被截短的結果；攔截與記錄工具的函式也照常執行。
func TestSubtaskToolsSeeTheSubtaskTranscript(t *testing.T) {
	model := &subtaskModel{plan: [][]domain.ToolCall{{subtaskCall("c1", "查 A")}}, child: func(_ context.Context, _ string, turn int) (domain.ModelResponse, error) {
		if turn < 2 {
			return readCall(fmt.Sprint("r", turn), fmt.Sprintf("%d.go", turn)), nil
		}
		return answer("結論"), nil
	}}
	f := newSubtaskFixture(model)
	seen := [][]string{}
	f.runner.Tools.(*fakeTools).execute = func(ctx context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		contents := []string{}
		if reader := ports.TranscriptFrom(ctx); reader != nil {
			messages, err := reader.ListRecentMessages(ctx, "session_test", 128)
			if err != nil {
				t.Error(err)
			}
			for _, message := range messages {
				if message.Role != "assistant" {
					contents = append(contents, message.Content)
				}
			}
		}
		seen = append(seen, contents)
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "內容 " + call.ID}, nil
	}
	before, after := 0, 0
	f.runner.BeforeTool = func(_ context.Context, _ domain.Session, call domain.ToolCall) error {
		before++
		if call.ID == "r1" {
			return errors.New("不允許讀取")
		}
		return nil
	}
	f.runner.AfterTool = func(_ context.Context, _ domain.Session, _ domain.ToolCall, result domain.ToolExecution) domain.ToolExecution {
		after++
		return result
	}
	if _, err := f.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || !slices.Equal(seen[0], []string{"查 A"}) {
		t.Errorf("工具看到的紀錄 = %q", seen)
	}
	if before != 3 || after < 2 {
		t.Errorf("執行前 %d 次、執行後 %d 次", before, after)
	}
}

// 視窗未知的模型：主要對話已經證實可以接受的長度，子任務直接沿用，不必重新試探。
func TestSubtaskInheritsTheProvenWindow(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "local", "test"
	manager := &ContextManager{Capabilities: &fakeCapabilities{}, Config: ContextConfig{MaxEstimatedTokens: 200_000}}
	manager.observeInput(session, inputProjection{expected: 60_000}, 60_000, false)
	child := manager.forSubtask(&subtaskTranscript{})
	if want := manager.assumedWindow(session); want == 0 || child.assumedWindow(session) != want {
		t.Errorf("沿用 %d，應為 %d", child.assumedWindow(session), want)
	}
	child.observeInput(session, inputProjection{expected: 90_000}, 90_000, false)
	if manager.assumedWindow(session) == child.assumedWindow(session) {
		t.Error("兩者不應共用同一份紀錄")
	}
}

func TestSubtaskTranscriptReadsBackWhatWasWritten(t *testing.T) {
	ctx, transcript := context.Background(), &subtaskTranscript{}
	for index := range 5 {
		saved, err := transcript.AppendEntry(ctx, "s", domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: fmt.Sprint(index), Content: fmt.Sprint("內容 ", index)}})
		if err != nil || saved.Sequence != int64(index+1) || saved.ID == "" || saved.SessionID != "s" || saved.CreatedAt.IsZero() {
			t.Fatalf("%+v %v", saved, err)
		}
	}
	if _, err := transcript.AppendEntry(ctx, "s", domain.SessionEntry{Type: "marker"}); err != nil {
		t.Fatal(err)
	}
	page, more, err := transcript.ListEntriesPage(ctx, "s", 1, 2)
	if err != nil || !more || len(page) != 2 || page[0].Sequence != 2 {
		t.Errorf("%+v %v %v", page, more, err)
	}
	if page, more, _ = transcript.ListEntriesPage(ctx, "s", 99, 2); more || len(page) != 0 {
		t.Errorf("超出範圍 %+v %v", page, more)
	}
	rest, err := transcript.ListEntriesAfter(ports.WithOmittedContent(ctx, []int64{4}), "s", 3)
	if err != nil || len(rest) != 3 || rest[0].Message.Content != "" || rest[1].Message.Content != "內容 4" {
		t.Errorf("%+v %v", rest, err)
	}
	// 省略內容不可改到保存的紀錄。
	messages, _ := transcript.ListRecentMessages(ctx, "s", 2)
	if len(messages) != 2 || messages[0].Content != "內容 3" {
		t.Errorf("%+v", messages)
	}
	if latest, err := transcript.LatestEntryOfType(ctx, "s", domain.SessionEntryMessage); err != nil || latest.Sequence != 5 {
		t.Errorf("%+v %v", latest, err)
	}
	if _, err := transcript.LatestEntryOfType(ctx, "s", "none"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("%v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := transcript.AppendEntry(canceled, "s", domain.SessionEntry{}); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}
