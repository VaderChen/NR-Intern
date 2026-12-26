package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/tokens"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func widenDefinitions(server string, count int) []domain.ToolDefinition {
	subjects := []string{"製令 工單", "庫存 物料", "設備 機台", "不良 檢驗"}
	var result []domain.ToolDefinition
	for index := range count {
		result = append(result, domain.ToolDefinition{
			Name: fmt.Sprintf("mcp__%s__tool_%02d", server, index), Description: subjects[index%len(subjects)] + " 明細", ReadOnly: true,
			InputSchema: map[string]any{"type": "object"},
		})
	}
	return result
}

func widenBuiltins() []domain.ToolDefinition {
	return []domain.ToolDefinition{
		{Name: "file_read", Label: "讀取檔案"}, {Name: "directory_list", Label: "列出目錄"}, {Name: "plan_get", Label: "讀取工作計畫"},
		{Name: "file_compare", Label: "比對檔案", Description: "比較兩個檔案的差異"}, {Name: "document_create", Label: "建立文件", Description: "建立 Excel 報告"},
		{Name: "wait_for", Label: "等待", Description: "等待進度完成"}, {Name: "plan_loop_interrupt", Label: "中止 LOOP", Description: "沒有必要繼續時中止"},
	}
}

func shownNames(retriever *toolRetriever, definitions []domain.ToolDefinition) []string {
	var names []string
	for _, definition := range retriever.stage(definitions) {
		names = append(names, definition.Name)
	}
	return names
}

// 目錄必須更換時一併補足同一個 Server 與內建工具；沒有更換、沒有預算或放不下時不多帶。
func TestCatalogChangeWidensOnce(t *testing.T) {
	definitions := slices.Concat(widenBuiltins(), widenDefinitions("erp", 16), widenDefinitions("other", 8))
	start := func(budget int) (*toolRetriever, []string) {
		retriever := newToolRetriever(definitions, "製令明細", true)
		retriever.counter, retriever.widenBudget = tokens.NewHeuristicCounter(), budget
		retriever.carry(nil, true, "查詢製令")
		return retriever, shownNames(retriever, definitions)
	}
	server := func(names []string, prefix string) int {
		return len(slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !strings.HasPrefix(name, prefix) }))
	}

	_, plain := start(0)
	if server(plain, "mcp__erp__") >= 16 || slices.Contains(plain, "document_create") {
		t.Fatalf("上游沒有快取卻補足目錄：%v", plain)
	}

	// 只提到 erp 的主題時，另一個 Server 不應因補足而進入目錄。
	only := newToolRetriever(slices.Concat(widenBuiltins(), widenDefinitions("erp", 16)), "製令", true)
	only.counter, only.widenBudget = tokens.NewHeuristicCounter(), 100_000
	only.carry([]string{"mcp__erp__tool_00"}, true, "庫存")
	wide := shownNames(only, definitions)
	if server(wide, "mcp__erp__") != 16 || server(wide, "mcp__other__") != 0 || !slices.Contains(wide, "document_create") || slices.Contains(wide, "wait_for") {
		t.Fatalf("補足後的目錄錯誤：%v", wide)
	}
	for _, question := range []string{"設備", "不良", "整理成 Excel"} {
		only.carry(only.catalog(), true, question)
		if again := shownNames(only, definitions); !slices.Equal(again, wide) {
			t.Fatalf("「%s」之後又更換了目錄：%v", question, again)
		}
	}

	// 整組放不下時只補相關的工具，也不再補其他組。
	big := slices.Concat(widenBuiltins(), widenDefinitions("erp", 80))
	partial := newToolRetriever(big, "製令", true)
	partial.counter, partial.widenBudget = tokens.NewHeuristicCounter(), 100_000
	partial.carry(nil, true, "製令")
	names := shownNames(partial, big)
	if server(names, "mcp__erp__") != 20 || slices.Contains(names, "document_create") {
		t.Fatalf("放不下整組時仍多帶工具：%v", names)
	}

	// 整組公開過的 Server 占滿名額後又要更換時，其餘工具仍應保留，回到原本的主題不必再換一次。
	full := slices.Concat(widenBuiltins(), widenDefinitions("erp", widenedCatalogLimit))
	kept := newToolRetriever(full, "製令", true)
	kept.counter, kept.widenBudget = tokens.NewHeuristicCounter(), 100_000
	kept.carry(nil, true, "製令")
	if names := shownNames(kept, full); server(names, "mcp__erp__") != widenedCatalogLimit {
		t.Fatalf("沒有整組補足：%v", names)
	}
	kept.carry(kept.catalog(), true, "整理成 Excel")
	if names := shownNames(kept, full); server(names, "mcp__erp__") < widenedCatalogLimit-4 || !slices.Contains(names, "document_create") || len(kept.catalog()) > widenedCatalogLimit {
		t.Fatalf("更換後丟掉了先前的工具：%v", names)
	}

	// find_tools 取回新工具時同樣一次補足。
	found := newToolRetriever(definitions[:len(widenBuiltins())+16], "", true)
	found.counter, found.widenBudget = tokens.NewHeuristicCounter(), 100_000
	found.execute(domain.ToolCall{Name: findToolsToolName, Arguments: map[string]any{"query": "庫存"}})
	if names := shownNames(found, definitions); server(names, "mcp__erp__") != 16 {
		t.Fatalf("取回新工具後沒有補足：%v", names)
	}
}

// Shell 失敗後開放備援工具時目錄本來就會改變，要一次補足；沒有工具因此出現時不可改變目錄。
func TestFallbackWidensOnlyWhenTheCatalogChanges(t *testing.T) {
	// directory_create 屬於備援工具，選入後要等 Shell 失敗才列出。
	definitions := append(widenBuiltins(), domain.ToolDefinition{Name: systemShellToolName}, domain.ToolDefinition{Name: "directory_create", Label: "封存", Description: "封存舊紀錄"})
	for index := range definitions {
		definitions[index].ReadOnly = definitions[index].Name != systemShellToolName && definitions[index].Name != "directory_create"
	}
	definitions = slices.Concat(definitions, widenDefinitions("erp", 16))
	for topic, changes := range map[string]bool{"封存": true, "製令": false} {
		retriever := newToolRetriever(definitions, topic, true)
		retriever.carry(nil, true, topic)
		retriever.counter = tokens.NewHeuristicCounter()
		before := shownNames(retriever, stagedToolDefinitions(definitions, false))
		if slices.Contains(before, "directory_create") {
			t.Fatalf("「%s」：Shell 失敗前就公開了備援工具", topic)
		}
		retriever.widenBudget = 100_000
		retriever.unlocked(definitions)
		after := shownNames(retriever, definitions)
		if changes && (!slices.Contains(after, "directory_create") || !slices.Contains(after, "document_create")) {
			t.Errorf("「%s」：目錄改變卻沒有一次補足：%v", topic, after)
		}
		if !changes && !slices.Equal(before, after) {
			t.Errorf("「%s」：沒有需要列出的工具卻改變了目錄：%v → %v", topic, before, after)
		}
	}
}

// Shell 失敗使目錄改變之後，同一個對話再換主題不應再改變一次。
func TestShellFailureBreaksThePrefixOnce(t *testing.T) {
	definitions := append(widenBuiltins(), domain.ToolDefinition{Name: systemShellToolName}, domain.ToolDefinition{Name: "archive_records", Label: "封存", Description: "封存舊紀錄"})
	for index := range definitions {
		definitions[index].ReadOnly = definitions[index].Name != systemShellToolName && definitions[index].Name != "archive_records"
	}
	usage := domain.Usage{InputTokens: 50_000, CacheReadTokens: 40_000}
	model := &scriptedModel{responses: []domain.ModelResponse{
		{Content: "請說明範圍。", Usage: usage},
		{ToolCalls: []domain.ToolCall{{ID: "c1", Name: systemShellToolName, Arguments: map[string]any{"command": "archive"}}}, Usage: usage},
		{Content: "指令失敗。", Usage: usage},
		{Content: "完成。", Usage: usage},
	}}
	runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{definitions: slices.Concat(definitions, widenDefinitions("erp", 16)),
		execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "exit 1", IsError: true}, nil
		}})
	runner.ToolCallMode = ToolCallModeNative
	runner.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 1_000_000}}
	for _, input := range []string{"封存", "封存全部", "整理成 Excel"} {
		if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: input}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(model.requests) != 4 {
		t.Fatalf("requests = %d", len(model.requests))
	}
	names := func(index int) []string { return availableToolNamesSorted(model.requests[index].Tools) }
	if slices.Contains(names(1), "archive_records") || !slices.Contains(names(2), "archive_records") {
		t.Fatalf("備援工具公開的時機錯誤：%v → %v", names(1), names(2))
	}
	if !slices.Equal(names(2), names(3)) {
		t.Fatalf("換主題後又更換了目錄：%v → %v", names(2), names(3))
	}
}

// 日常用語與常駐工具就能完成的提問不算換主題；提到新對象時仍要更換。
func TestEverydayRequestsKeepTheCatalog(t *testing.T) {
	definitions := slices.Concat(widenBuiltins(), widenDefinitions("erp", 16))
	for question, want := range map[string]string{
		"繼續": "", "再試一次": "", "現在進度如何": "", "計畫進度如何": "", "看一下目錄": "", "第二個檔案寫了什麼": "", "搜尋這些檔案": "",
		"比較兩個檔案的差異": "file_compare", "把檔案整理成 Excel": "document_create", "等待完成": "wait_for", "中止 LOOP": "plan_loop_interrupt", "設備有沒有問題": "mcp__erp__tool_02",
	} {
		retriever := newToolRetriever(definitions, question, true)
		retriever.carry(nil, true, question)
		names := retriever.catalog()
		if want == "" && len(names) != 0 || want != "" && !slices.Contains(names, want) {
			t.Errorf("「%s」之後的目錄 = %v，應包含 %q", question, names, want)
		}
	}
}

// 上游確實有快取時，換過一次主題之後的提問不應再改變工具清單；沒有快取時維持精簡。
func TestTopicChangesBreakThePrefixOnceSmoke(t *testing.T) {
	for _, cached := range []int{0, 40_000} {
		sessions := newMemorySessions(testSession())
		model := &scriptedModel{responses: []domain.ModelResponse{{Content: "完成。", Usage: domain.Usage{InputTokens: 50_000, CacheReadTokens: cached}}}}
		runner := newTestRunner(sessions, model, &fakeTools{definitions: slices.Concat(widenBuiltins(), widenDefinitions("erp", 16))})
		runner.ToolCallMode = ToolCallModeNative
		runner.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 1_000_000}}
		var counts []int
		for run, question := range []string{"看一下目錄", "查詢製令", "庫存明細", "設備明細", "整理成 Excel", "繼續"} {
			if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: testSession(), UserInput: question}, nil); err != nil {
				t.Fatal(err)
			}
			counts = append(counts, len(model.lastRequest().Tools))
		}
		changes := 0
		for index := 1; index < len(counts); index++ {
			if counts[index] != counts[index-1] {
				changes++
			}
		}
		if cached > 0 && changes != 1 || cached == 0 && changes < 3 {
			t.Fatalf("快取 %d：各次請求的工具數 %v", cached, counts)
		}
	}
}
