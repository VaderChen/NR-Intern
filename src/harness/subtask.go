package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// 子任務讓模型把「要查閱大量資料、只需要結論」的工作交給獨立的對話。查閱的內容不進入主要對話，
// 主要對話因此較少壓縮，也不必在之後的每一輪重複送出；互不相關的查閱可以同時進行。
//
// 子任務只能使用本機唯讀工具與受信任的唯讀 MCP 工具，不能改檔案、執行命令、詢問使用者或再建立子任務，
// 所以不需要核准，中斷後也可以直接重做。用量計入主要工作的上限。

const (
	subtaskToolName = "subtask_run"
	// maxParallelSubtasks 是同時進行的上限，其餘排隊等候。
	maxParallelSubtasks = 3
	// subtaskMaxTurns 是單一子任務的回合上限；接近上限時會要求交出目前的結論。
	subtaskMaxTurns = 30
	maxSubtaskInput = 8_000
	// maxSubtaskSteps 是隨結果保存的步驟說明則數，供使用者了解子任務查了什麼。
	maxSubtaskSteps = 60
)

const subtaskRules = `## 子任務

你正在執行主要對話交付的查閱工作。只能讀取資料，不能修改檔案、執行命令或詢問使用者，也看不到主要對話；資訊不足時照現有內容完成，並說明缺少什麼。

最後一則回覆會原文交回主要對話：先寫結論，再列出依據（檔案路徑與行號或資料來源）。沒有查到或無法確認的部分要明說，不可推測。不要貼上大段原文，控制在 1,500 字以內。`

var subtaskDefinition = func() domain.ToolDefinition {
	definition := domain.ToolDefinition{
		Name:     subtaskToolName,
		Label:    "子任務",
		Version:  "1.0.0",
		Category: "subtask",
		Description: "把要查閱大量資料、但只需要結論的工作交給獨立的子任務，例如在許多檔案中找出某項行為的實作，或比較多份文件。" +
			"查閱的內容不占用這段對話，只傳回結論。互不相關的查閱可以在同一輪同時呼叫。" +
			"子任務只能讀取，不能修改檔案、執行命令或詢問使用者。已經知道要看哪一兩個檔案時請直接讀取。",
		Platforms:    []string{"darwin", "linux", "windows"},
		Capabilities: []string{"read", "context-isolation"},
		ReadOnly:     true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"task": map[string]any{
					"type": "string", "maxLength": maxSubtaskInput,
					"description": "要查明什麼、從哪些路徑找起、要回報哪些內容。子任務看不到這段對話，必須寫出所需的背景。",
				},
			},
			"required": []string{"task"},
		},
	}
	definition.ContractID = domain.ToolContractFingerprint(definition, "harness")
	return definition
}()

type subtaskStateKey struct{}

// subtaskState 是一個 Run 的子任務狀態。子任務只在工具執行期間進行，此時 Run 迴圈正在等待，
// 不會同時讀寫 runBudgetTracker；子任務之間則以 mu 保護累計用量。
type subtaskState struct {
	// slots 限制同時進行的數量，取得的編號同時決定子任務的識別碼，見 newSubtask。
	slots chan int
	// session 與 thinkingMode 是目前採用的模型設定，執行工具之前更新。
	session      domain.Session
	thinkingMode string

	mu sync.Mutex
	// reserved 是進行中的子任務已分到的額度，計算下一個子任務的額度時先扣除。
	reserved  domain.RunBudget
	reported  domain.Usage
	byModel   []domain.RunUsage
	tokens    int
	toolCalls int
}

// SetSubtasks 讓管理介面切換子任務；已開始的 Run 維持啟動時的設定。
func (r *Runner) SetSubtasks(enabled bool) {
	if r == nil {
		return
	}
	r.budgetMu.Lock()
	r.Subtasks = enabled
	r.budgetMu.Unlock()
}

// withSubtasks 在 Run 開始時決定這次是否提供子任務；子任務本身的 Runner 一律不提供。
func (r *Runner) withSubtasks(ctx context.Context) (context.Context, *subtaskState) {
	r.budgetMu.RLock()
	defer r.budgetMu.RUnlock()
	var state *subtaskState
	if r.Subtasks {
		state = &subtaskState{slots: make(chan int, maxParallelSubtasks)}
		for slot := range maxParallelSubtasks {
			state.slots <- slot
		}
	}
	return context.WithValue(ctx, subtaskStateKey{}, state), state
}

// subtasksEnabled 以 Run 開始時的決定為準；不在 Run 之內（例如手動壓縮）時依目前的設定。
func (r *Runner) subtasksEnabled(ctx context.Context) bool {
	if state, ok := ctx.Value(subtaskStateKey{}).(*subtaskState); ok {
		return state != nil
	}
	r.budgetMu.RLock()
	defer r.budgetMu.RUnlock()
	return r.Subtasks
}

// use 更新子任務採用的模型設定。
func (s *subtaskState) use(session domain.Session, thinkingMode string) {
	if s != nil {
		s.session, s.thinkingMode = session, thinkingMode
	}
}

// toolDefinitions 是 Tools 的目錄加上子任務工具，仍依名稱排序。沒有任何可供子任務使用的工具時不加入。
func (r *Runner) toolDefinitions(ctx context.Context, session domain.Session) ([]domain.ToolDefinition, error) {
	definitions, err := r.Tools.Definitions(ctx, session)
	if err != nil || !r.subtasksEnabled(ctx) || !slices.ContainsFunc(definitions, availableToSubtask) {
		return definitions, err
	}
	index := slices.IndexFunc(definitions, func(definition domain.ToolDefinition) bool { return definition.Name > subtaskToolName })
	if index < 0 {
		index = len(definitions)
	}
	return slices.Insert(slices.Clone(definitions), index, subtaskDefinition), nil
}

// toolRuntime 回傳執行 name 的 Runtime。
func (r *Runner) toolRuntime(ctx context.Context, name string) ports.ToolRuntime {
	if name == subtaskToolName {
		if state, _ := ctx.Value(subtaskStateKey{}).(*subtaskState); state != nil {
			return &subtaskRuntime{runner: r, state: state}
		}
	}
	return r.Tools
}

func availableToSubtask(definition domain.ToolDefinition) bool {
	return localReadTool(definition) || definition.ReadOnly && isMCPToolName(definition.Name)
}

// subtaskRuntime 執行 subtask_run。
type subtaskRuntime struct {
	runner *Runner
	state  *subtaskState
}

func (t *subtaskRuntime) Definitions(context.Context, domain.Session) ([]domain.ToolDefinition, error) {
	return []domain.ToolDefinition{subtaskDefinition}, nil
}

func (t *subtaskRuntime) ResolveDefinition(context.Context, domain.Session, string) (domain.ToolDefinition, error) {
	return subtaskDefinition, nil
}

func (t *subtaskRuntime) Execute(ctx context.Context, session domain.Session, call domain.ToolCall, sink ports.ToolUpdateSink) (domain.ToolExecution, error) {
	failed := func(content string, state string) domain.ToolExecution {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: content, IsError: true, Details: map[string]any{"execution_state": state}}
	}
	task, _ := call.Arguments["task"].(string)
	if task = strings.TrimSpace(task); task == "" {
		return failed("需要 task：請完整說明要查明什麼、從哪裡找起，以及要回報哪些內容。", domain.ToolNotDispatched), nil
	}
	if size := utf8.RuneCountInString(task); size > maxSubtaskInput {
		return failed(fmt.Sprintf("task 共 %d 字，上限為 %d 字。資料請以路徑指定，由子任務自行讀取。", size, maxSubtaskInput), domain.ToolNotDispatched), nil
	}
	var slot int
	select {
	case slot = <-t.state.slots:
		defer func() { t.state.slots <- slot }()
	case <-ctx.Done():
		return failed("子任務尚未開始：操作已取消或逾時。", domain.ToolNotDispatched), nil
	}
	progress := &subtaskProgress{call: call, sink: sink}
	child, input := t.runner.newSubtask(ctx, session, t.state, slot, task)
	defer t.state.release(child.Budget)
	result, err := child.Run(ctx, input, progress.observe)
	details := map[string]any{"subtask": map[string]any{
		"turns": progress.turns, "tool_calls": progress.toolCalls, "usage": t.state.settle(result.Usage, progress.toolCalls),
	}, "steps": progress.steps}
	execution := domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: strings.TrimSpace(result.Message.Content), Details: details}
	switch {
	case err != nil:
		execution.Content = "子任務沒有完成：" + err.Error()
	case result.BudgetExceeded != nil:
		execution.Content = fmt.Sprintf("子任務用完額度（%s），沒有交出結論。請縮小範圍後重試，或直接查閱最相關的資料。", result.BudgetExceeded.Resource)
	case execution.Content == "":
		execution.Content = "子任務沒有交出結論。"
	default:
		return execution, nil
	}
	// 子任務只讀取資料，沒有完成就是失敗，不會有結果未知的情形。
	execution.IsError, details["execution_state"] = true, domain.ToolFailed
	return execution, nil
}

// newSubtask 建立子任務的 Runner。沿用主要對話的指示與模型，紀錄與快取狀態各自獨立。
//
// 子任務的指示固定，識別碼也只在少數幾個之間輪流：先後的子任務因此會送往上游的同一份快取，
// 轉接層依對話保留的暫存內容也不會隨子任務的數量增加。
func (r *Runner) newSubtask(ctx context.Context, session domain.Session, state *subtaskState, slot int, task string) (*Runner, Input) {
	transcript := &subtaskTranscript{}
	budget := domain.RunBudget{MaxTurns: subtaskMaxTurns}
	if tracker, _ := ctx.Value(runBudgetContextKey{}).(*runBudgetTracker); tracker != nil {
		state.mu.Lock()
		budget.MaxTurns = min(budget.MaxTurns, tracker.budget.MaxTurns)
		budget.MaxTokens = subtaskShare(tracker.budget.MaxTokens, tracker.tokens+state.tokens+state.reserved.MaxTokens)
		budget.MaxToolCalls = subtaskShare(tracker.budget.MaxToolCalls, tracker.toolCalls+state.toolCalls+state.reserved.MaxToolCalls)
		state.reserved.MaxTokens += budget.MaxTokens
		state.reserved.MaxToolCalls += budget.MaxToolCalls
		state.mu.Unlock()
	}
	child := &Runner{
		Model:        r.Model,
		Tools:        &subtaskTools{parent: r.Tools, session: session, transcript: transcript},
		Sessions:     transcript,
		ToolCallMode: r.toolCallModeSnapshot(),
		Logger:       r.Logger,
		Budget:       budget,
		// 留下最後兩個回合整理結論，不會查到一半就用完回合。
		MaxAutonomousToolTurns: max(1, budget.MaxTurns-2),
		ToolRetrievalDisabled:  !r.toolRetrievalSnapshot(),
		ProjectDocuments:       r.projectDocumentsSnapshot(),
		SystemPrompt:           joinPromptSections(r.SystemPrompt, subtaskRules),
		Clock:                  r.Clock,
		BeforeTool:             r.BeforeTool,
		AfterTool:              r.AfterTool,
	}
	if r.Context != nil {
		child.Context = r.Context.forSubtask(transcript)
	}
	own := state.session
	own.ID = fmt.Sprintf("%s.subtask%d", session.ID, slot+1)
	return child, Input{Session: own, UserInput: task, ProviderID: own.ProviderID, Model: own.Model, ThinkingMode: state.thinkingMode}
}

func (s *subtaskState) release(budget domain.RunBudget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reserved.MaxTokens -= budget.MaxTokens
	s.reserved.MaxToolCalls -= budget.MaxToolCalls
}

// subtaskShare 是一個子任務可用的額度：尚未用掉、也還沒分出去的三分之一，合計不會超過主要工作的上限。0 代表沒有上限。
func subtaskShare(limit, used int) int {
	if limit <= 0 {
		return 0
	}
	return max(1, (limit-used)/maxParallelSubtasks)
}

// settle 累計子任務的用量，由 Run 迴圈以 absorb 取走。
func (s *subtaskState) settle(usage *domain.RunUsage, toolCalls int) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toolCalls += toolCalls
	if usage == nil {
		return nil
	}
	s.tokens += usage.TotalTokens
	s.reported.Add(domain.Usage{
		InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens,
		CacheReadTokens: usage.CacheReadTokens, CacheWriteTokens: usage.CacheWriteTokens, WebSearches: usage.WebSearches,
	})
	s.byModel = append(s.byModel, usage.ByModel...)
	return map[string]any{"input_tokens": usage.InputTokens, "output_tokens": usage.OutputTokens, "cache_read_tokens": usage.CacheReadTokens}
}

// absorb 把子任務的用量計入主要工作。
func (t *runBudgetTracker) absorb(state *subtaskState) {
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	t.tokens += state.tokens
	t.toolCalls += state.toolCalls
	t.reported.Add(state.reported)
	for _, usage := range state.byModel {
		t.addModelUsage(usage)
	}
	state.tokens, state.toolCalls, state.reported, state.byModel = 0, 0, domain.Usage{}, nil
}

// subtaskTools 讓子任務以主要對話的身分使用唯讀工具，工作目錄與權限都不變。
type subtaskTools struct {
	parent     ports.ToolRuntime
	session    domain.Session
	transcript ports.MessageReader
}

func (t *subtaskTools) Definitions(ctx context.Context, _ domain.Session) ([]domain.ToolDefinition, error) {
	definitions, err := t.parent.Definitions(ctx, t.session)
	return slices.DeleteFunc(slices.Clone(definitions), func(definition domain.ToolDefinition) bool { return !availableToSubtask(definition) }), err
}

func (t *subtaskTools) ResolveDefinition(ctx context.Context, _ domain.Session, name string) (domain.ToolDefinition, error) {
	definitions, err := t.Definitions(ctx, t.session)
	if err != nil {
		return domain.ToolDefinition{}, err
	}
	for _, definition := range definitions {
		if definition.Name == name {
			return definition, nil
		}
	}
	return domain.ToolDefinition{}, fmt.Errorf("%w: 子任務不能使用工具 %q", domain.ErrNotFound, name)
}

func (t *subtaskTools) Execute(ctx context.Context, _ domain.Session, call domain.ToolCall, sink ports.ToolUpdateSink) (domain.ToolExecution, error) {
	// 迴圈已依目錄核對過；這裡再確認一次，執行的工具必定是唯讀的。
	if _, err := t.ResolveDefinition(ctx, t.session, call.Name); err != nil {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: err.Error(), IsError: true, Details: map[string]any{"execution_state": domain.ToolNotDispatched}}, nil
	}
	return t.parent.Execute(ports.WithTranscript(ctx, t.transcript), t.session, call, sink)
}

// subtaskProgress 把子任務的步驟轉成工具進度；只列出工具與對象，不含內容。
type subtaskProgress struct {
	call             domain.ToolCall
	sink             ports.ToolUpdateSink
	turns, toolCalls int
	steps            []string
}

func (p *subtaskProgress) observe(event domain.EngineEvent) error {
	switch event.Type {
	case "turn.start":
		p.turns++
	case "tool.execution.start":
		p.toolCalls++
		name, _ := event.Payload["tool_name"].(string)
		arguments, _ := event.Payload["arguments"].(map[string]any)
		step := subtaskStep(name, arguments)
		if len(p.steps) < maxSubtaskSteps {
			p.steps = append(p.steps, step)
		}
		if p.sink != nil {
			return p.sink(domain.ToolExecution{
				ToolCallID: p.call.ID, ToolName: p.call.Name, Content: fmt.Sprintf("子任務第 %d 步：%s", p.toolCalls, step),
				Details: map[string]any{"phase": "subtask"},
			})
		}
	}
	return nil
}

func subtaskStep(name string, arguments map[string]any) string {
	for _, key := range []string{"path", "query", "pattern", "result_id"} {
		if value, _ := arguments[key].(string); strings.TrimSpace(value) != "" {
			return name + " " + truncateMiddle(strings.Join(strings.Fields(value), " "), 80)
		}
	}
	return name
}
