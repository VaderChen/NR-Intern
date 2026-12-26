package harness

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// catalogTools 模擬公開大量工具的 MCP Server：名稱與說明互有重疊，檢索的尾端名次很容易變動。
func catalogTools() []domain.ToolDefinition {
	subjects := []string{"製令 工單", "機台 設備", "部門 人員", "庫存 物料", "品質 檢驗", "出貨 訂單", "採購 供應商", "成本 報價"}
	actions := []string{"狀態 查詢", "數量 統計", "明細 清單", "歷史 紀錄"}
	var result []domain.ToolDefinition
	for i, subject := range subjects {
		for j, action := range actions {
			result = append(result, domain.ToolDefinition{
				Name: fmt.Sprintf("mcp__erp__tool_%02d", i*len(actions)+j), Description: subject + " " + action, ReadOnly: true,
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string", "description": subject}}},
			})
		}
	}
	return result
}

func catalogRatios(t *testing.T, questions []string) (*promptCacheServer, []float64) {
	t.Helper()
	const requests = 4
	server := newPromptCacheServer(t, "responses", func(request int) (string, string) {
		if request%requests == 0 {
			return "", ""
		}
		return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
	})
	runner, session := promptCacheRunner(t, server)
	tools := runner.Tools.(*fakeTools)
	tools.definitions = append(tools.definitions, catalogTools()...)
	for run, question := range questions {
		if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: question}, nil); err != nil {
			t.Fatal(err)
		}
	}
	all := promptCacheRatios(t, "responses", server.bodies)
	var first []float64
	for index := requests; index < len(all); index += requests {
		first = append(first, all[index])
	}
	t.Logf("各 Run 第一次請求可命中比例：%.2f", first)
	return server, first
}

// 需要的工具都用過之後，來回切換提問不應再更換工具目錄；第一次提到新主題時，
// 新主題的工具必須立刻出現在目錄裡，這幾次無法重用快取。
func TestToolCatalogStaysStableAcrossRunsSmoke(t *testing.T) {
	server, ratios := catalogRatios(t, []string{
		"查詢製令目前狀態", "這些製令的數量是多少？", "再列出製令明細", "哪些製令的歷史紀錄有異常",
		"整理成一段說明", "回頭看製令狀態", "部門人員明細", "製令數量再確認一次", "部門人員統計", "製令狀態最後確認",
	})
	introducesTools := map[int]bool{1: true, 2: true, 3: true, 6: true}
	for index, ratio := range ratios {
		if run := index + 1; !introducesTools[run] && ratio < 0.8 {
			t.Errorf("第 %d 個 Run 只有 %.2f 可由快取供應", run+1, ratio)
		}
	}
	if body := string(server.bodies[6*4]); !strings.Contains(body, `"mcp__erp__tool_10"`) || !strings.Contains(body, `"mcp__erp__tool_00"`) {
		t.Fatal("換主題後的目錄應同時包含新工具與先前使用的工具")
	}
}

// 記憶只保留近期對話，且目錄大小有上限。
func TestToolCatalogMemoryIsBoundedSmoke(t *testing.T) {
	now := time.Now()
	var memory sessionMemory[[]string]
	for index := range sessionMemoryLimit + 50 {
		memory.store(fmt.Sprintf("session_%d", index), []string{"tool"}, now.Add(time.Duration(index)*time.Second))
	}
	if _, kept := memory.load("session_0", now); kept || len(memory.items) != sessionMemoryLimit {
		t.Fatalf("對話數沒有上限：%d", len(memory.items))
	}
	last := fmt.Sprintf("session_%d", sessionMemoryLimit+49)
	_, recent := memory.load(last, now)
	if _, expired := memory.load(last, now.Add(2*sessionMemoryLifetime)); !recent || expired {
		t.Fatal("近期目錄應沿用，過期目錄不應沿用")
	}

	definitions := catalogTools()
	previous := make([]string, 0, len(definitions)+1)
	for _, definition := range definitions[4:] {
		previous = append(previous, definition.Name)
	}
	retriever := newToolRetriever(definitions, "查詢製令目前狀態", true)
	retriever.carry(append(previous, "mcp__removed__tool"), true, "查詢製令目前狀態")
	names := retriever.catalog()
	if len(names) != carriedCatalogLimit || retriever.revealedCount() != len(names) || names[0] != "mcp__erp__tool_00" {
		t.Fatalf("更換後的目錄錯誤：%v", names)
	}
}

// 只對上通用動詞的提問沒有換主題，不更換目錄；同一句話提到明確對象時才更換。
func TestToolCatalogIgnoresGenericWordsSmoke(t *testing.T) {
	definitions := append(catalogTools(), domain.ToolDefinition{Name: "document_create", Label: "建立文件", Description: "整理內容並建立 Excel 報告"})
	for question, want := range map[string]bool{"建立計畫並整理重點": false, "查詢": false, "整理成 Excel": true, "建立文件": true} {
		retriever := newToolRetriever(definitions, question, true)
		retriever.carry([]string{"mcp__erp__tool_00", "mcp__erp__tool_01"}, true, question)
		if names := retriever.catalog(); slices.Contains(names, "document_create") != want || !want && len(names) != 2 {
			t.Errorf("「%s」之後的目錄 = %v", question, names)
		}
	}
}
