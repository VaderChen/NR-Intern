package harness

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func addedToolNames(request domain.ModelRequest) []string {
	var names []string
	for index := range request.History {
		for _, definition := range request.History[index].AddedTools() {
			names = append(names, definition.Name)
		}
	}
	return names
}

// addedToolsCapabilities 的上游可以在對話中途接受新工具；onlyModel 不是空字串時，只有該模型支援。
type addedToolsCapabilities struct{ onlyModel string }

func (c addedToolsCapabilities) Capabilities(_, model string) domain.ModelCapabilities {
	return domain.ModelCapabilities{ContextWindow: 1_000_000, AddedTools: c.onlyModel == "" || c.onlyModel == model}
}

func nativeCall(name string, arguments map[string]any) domain.ModelResponse {
	return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: domain.NewID("call"), Name: name, Arguments: arguments}},
		Usage: domain.Usage{InputTokens: 100_000, CacheReadTokens: 90_000}}
}

// 上游能在中途接受新工具時，Shell 失敗後的備援、find_tools 取回的工具、下一個 Run 相關的工具與重新啟動，
// 都只在對話後面追加定義：開頭的工具清單不變，每次請求都延伸上一次的內容。
func TestAddedToolsKeepThePromptPrefix(t *testing.T) {
	model := &scriptedModel{responses: []domain.ModelResponse{
		nativeCall("file_read", map[string]any{"path": "a"}), nativeCall(systemShellToolName, map[string]any{"command": "x"}),
		nativeCall("workspace_delete", map[string]any{"path": "a"}), nativeCall(findToolsToolName, map[string]any{"query": "mcp__erp__tool_05"}),
		nativeCall("mcp__erp__tool_05", map[string]any{"path": "b"}), textAnswer("第一個答案"),
		textAnswer("第二個答案"),
		nativeCall("mcp__erp__tool_16", map[string]any{"path": "c"}), textAnswer("第三個答案"),
	}}
	sessions := newMemorySessions(testSession())
	executed := map[string]string{}
	tools := &fakeTools{definitions: append([]domain.ToolDefinition{{Name: "file_read", ReadOnly: true}, {Name: systemShellToolName}, {Name: "workspace_delete", Description: "刪除 檔案"}}, catalogTools()...),
		execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			executed[call.Name] = call.ExpectedContractID
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok", IsError: call.Name == systemShellToolName}, nil
		}}
	start := func() *Runner {
		runner := newTestRunner(sessions, model, tools)
		runner.ToolCallMode, runner.Budget.MaxTurns = ToolCallModeNative, 8
		runner.Context.Capabilities = addedToolsCapabilities{}
		return runner
	}
	run := 0
	ask := func(runner *Runner, question string) {
		t.Helper()
		run++
		if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: testSession(), UserInput: question}, nil); err != nil {
			t.Fatal(err)
		}
	}
	first := start()
	ask(first, "刪除 檔案")
	ask(first, "品質 檢驗 狀態 查詢")
	second := start() // 重新啟動後由保存的狀態接續。
	ask(second, "你好")

	requests := model.requests
	if len(requests) != 9 {
		t.Fatalf("requests = %d", len(requests))
	}
	assertRequestsExtend(t, requests)
	for index, request := range requests {
		if len(request.Tools) != len(requests[0].Tools) {
			t.Fatalf("第 %d 次請求改變了開頭的工具清單", index+1)
		}
		seen := map[string]bool{}
		for _, definition := range requestDefinitions(request) {
			if seen[definition.Name] {
				t.Fatalf("第 %d 次請求重複提供 %s", index+1, definition.Name)
			}
			seen[definition.Name] = true
		}
	}
	for name, index := range map[string]int{"workspace_delete": 2, "mcp__erp__tool_05": 4, "mcp__erp__tool_16": 6} {
		if slices.Contains(addedToolNames(requests[index-1]), name) || !slices.Contains(addedToolNames(requests[index]), name) {
			t.Errorf("%s 應從第 %d 次請求起提供：%v", name, index+1, addedToolNames(requests[index]))
		}
		if note := lastNoteWith(requests[index], "以下工具從現在起也可以直接呼叫"); !strings.Contains(note, name) {
			t.Errorf("註記沒有提到 %s：%q", name, note)
		}
	}
	if executed["workspace_delete"] == "" || executed["mcp__erp__tool_05"] == "" || executed["mcp__erp__tool_16"] == "" {
		t.Errorf("沒有以模型看過的契約執行：%v", executed)
	}

	// 提供過的工具消失時，舊的定義不能留在提示裡：重建整份目錄。
	tools.definitions = slices.DeleteFunc(slices.Clone(tools.definitions), func(definition domain.ToolDefinition) bool { return definition.Name == "mcp__erp__tool_05" })
	ask(second, "你好")
	last := model.lastRequest()
	if names := addedToolNames(last); len(names) != 0 || !definitionNamed(last.Tools, "workspace_delete") || definitionNamed(last.Tools, "mcp__erp__tool_05") {
		t.Errorf("移除工具後應重建目錄：註記 %v", names)
	}
}

// 換到不支援的模型時改列在工具清單，換回來時也不沿用只對另一個模型成立的安排。
func TestAddedToolsFollowTheModel(t *testing.T) {
	model := &scriptedModel{responses: []domain.ModelResponse{
		nativeCall(findToolsToolName, map[string]any{"query": "mcp__erp__tool_05"}), textAnswer("一"), textAnswer("二"), textAnswer("三"), textAnswer("四"),
	}}
	tools := &fakeTools{definitions: append([]domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, catalogTools()...)}
	runner := newTestRunner(newMemorySessions(testSession()), model, tools)
	runner.ToolCallMode, runner.Context.Capabilities = ToolCallModeNative, addedToolsCapabilities{onlyModel: "official"}
	const name = "mcp__erp__tool_05"
	for index, step := range []struct {
		model        string
		added, wants bool
	}{{"official", true, true}, {"other", false, true}, {"other", false, true}, {"official", false, true}} {
		if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", index), Session: testSession(), UserInput: "你好", Model: step.model}, nil); err != nil {
			t.Fatal(err)
		}
		last := model.lastRequest()
		if added := slices.Contains(addedToolNames(last), name); added != step.added || definitionNamed(last.Tools, name) == step.added {
			t.Errorf("第 %d 題（%s）：由註記提供 %v、列在清單 %v", index+1, step.model, added, definitionNamed(last.Tools, name))
		}
	}
}

func TestOfferToolsRebuildsWhenADefinitionChanges(t *testing.T) {
	definition := func(name, description, version string) domain.ToolDefinition {
		return domain.ToolDefinition{Name: name, Description: description, ContractID: name + version, InputSchema: map[string]any{"type": "object"}}
	}
	a, b := definition("a", "甲", "1"), definition("b", "乙", "1")
	for name, test := range map[string]struct {
		listed, wantOpening []string
		active              []domain.ToolDefinition
		wantNotes           int
	}{
		"沒有變動":        {[]string{"a"}, []string{"a"}, []domain.ToolDefinition{a, b}, 1},
		"只有來源版本不同":    {[]string{"a"}, []string{"a"}, []domain.ToolDefinition{a, definition("b", "乙", "2")}, 1},
		"再新增一個":       {[]string{"a"}, []string{"a"}, []domain.ToolDefinition{a, b, definition("c", "丙", "1")}, 2},
		"說明改變":        {[]string{"a"}, []string{"a", "b"}, []domain.ToolDefinition{a, definition("b", "新的說明", "2")}, 0},
		"提供過的工具移除":    {[]string{"a"}, []string{"a"}, []domain.ToolDefinition{a}, 0},
		"開頭的工具移除":     {[]string{"a", "x"}, []string{"a", "b"}, []domain.ToolDefinition{a, b}, 0},
		"沒有先前的目錄":     {nil, []string{"a", "b"}, []domain.ToolDefinition{a, b}, 0},
		"提供過的改列在開頭目錄": {[]string{"a", "b"}, []string{"a", "b"}, []domain.ToolDefinition{a, b}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			notes := &runNotes{}
			notes.offerTools([]string{"a"}, []domain.ToolDefinition{a, b})
			opening, _ := notes.offerTools(test.listed, test.active)
			var names []string
			for _, definition := range opening {
				names = append(names, definition.Name)
			}
			count := 0
			for _, entry := range notes.entries {
				if offersTools(entry) {
					count++
				}
			}
			if !slices.Equal(names, test.wantOpening) || count != test.wantNotes {
				t.Errorf("開頭目錄 %v、註記 %d 則，預期 %v、%d", names, count, test.wantOpening, test.wantNotes)
			}
		})
	}
}

// 能在中途新增工具時，換主題只加入相關的新工具：先前公開的超過一般上限也不移出，移出才會讓整段歷史重新計算。
func TestCarryOnlyAddsWhenToolsCanBeAdded(t *testing.T) {
	definitions := catalogTools()
	var previous []string
	for _, definition := range definitions[:carriedCatalogLimit+2] {
		previous = append(previous, definition.Name)
	}
	retriever := newToolRetriever(definitions, "你好", true)
	retriever.adding = true
	retriever.carry(previous, true, "成本 報價 狀態 查詢")
	names := retriever.catalog()
	for _, name := range previous {
		if !slices.Contains(names, name) {
			t.Errorf("移出了先前公開的 %s", name)
		}
	}
	if !slices.Contains(names, "mcp__erp__tool_28") || retriever.changed {
		t.Errorf("沒有加入相關的新工具，或仍要補足目錄：%v", names)
	}
}
