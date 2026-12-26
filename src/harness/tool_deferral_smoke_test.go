package harness

import (
	"AgenticService/src/adapters/openaicompat"
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// modelCatalog 讓 Context 取得轉接層實際宣告的能力，與正式組態一致。
type modelCatalog struct {
	model interface {
		Capabilities(string) domain.ModelCapabilities
	}
}

func (c modelCatalog) Capabilities(_, model string) domain.ModelCapabilities {
	return c.model.Capabilities(model)
}

func useModelCapabilities(runner *Runner) {
	runner.Context.Capabilities = modelCatalog{runner.Model.(*openaicompat.Model)}
}

type deferralRun struct {
	server  *promptCacheServer
	reports []promptPrefixReport
	runner  *Runner
	session domain.Session
	run     int
}

func newDeferralRun(t *testing.T, deferTools bool, toolCall func(int) (string, string)) *deferralRun {
	t.Helper()
	value := &deferralRun{server: newPromptCacheServer(t, "claude", toolCall)}
	value.server.deferTools = deferTools
	value.runner, value.session = promptCacheRunner(t, value.server)
	useModelCapabilities(value.runner)
	tools := value.runner.Tools.(*fakeTools)
	for index, definition := range catalogTools() {
		definition.Capabilities = []string{"mcp"}
		definition.ServerInstructions = fmt.Sprintf("Server %d 的操作說明", index%4)
		tools.definitions = append(tools.definitions, definition)
	}
	return value
}

func (d *deferralRun) ask(t *testing.T, question string) {
	t.Helper()
	d.run++
	_, err := d.runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", d.run), Session: d.session, UserInput: question}, func(event domain.EngineEvent) error {
		if prefix, ok := event.Payload["prompt_prefix"].(promptPrefixReport); ok && event.Type == "turn.usage" {
			d.reports = append(d.reports, prefix)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func thinkingBlocks(body []byte) int { return strings.Count(string(body), `"type":"thinking"`) }

// 每個 Run 都會用 find_tools 取得新工具並立刻呼叫。延後載入時工具清單必須維持不變：
// 快取持續命中，而且先前的思考區塊不會因為前綴改變而被捨棄。
func TestDeferredToolsKeepThePromptPrefixSmoke(t *testing.T) {
	questions := []string{"查詢製令目前狀態", "庫存物料還有多少", "出貨訂單明細", "採購供應商統計", "成本報價紀錄"}
	searches := []string{"品質 檢驗", "庫存 物料", "出貨 訂單", "採購 供應商", "成本 報價"}
	scenario := func(deferTools bool) (*deferralRun, []float64) {
		var value *deferralRun
		value = newDeferralRun(t, deferTools, func(request int) (string, string) {
			run := (request - 1) / 4
			switch request % 4 {
			case 1:
				return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
			case 2:
				return findToolsToolName, fmt.Sprintf(`{"query":%q}`, searches[run])
			case 3:
				matches := newToolRetriever(catalogTools(), "", true).search(searches[run], 1)
				return matches[0].Name, fmt.Sprintf(`{"path":"tool-%d"}`, request)
			}
			return "", ""
		})
		for _, question := range questions {
			value.ask(t, question)
		}
		return value, promptCacheRatios(t, "claude", value.server.bodies)
	}

	before, beforeRatios := scenario(false)
	after, afterRatios := scenario(true)
	average := func(values []float64) float64 {
		total := 0.0
		for _, value := range values[1:] {
			total += value
		}
		return total / float64(len(values)-1)
	}
	t.Logf("可命中比例（一般）：%.2f，平均 %.2f", beforeRatios, average(beforeRatios))
	t.Logf("可命中比例（延後載入）：%.2f，平均 %.2f", afterRatios, average(afterRatios))
	for index, ratio := range afterRatios[1:] {
		if ratio < 0.75 {
			t.Errorf("第 %d 次請求只有 %.2f 可由快取供應：%+v", index+2, ratio, after.reports[index+1])
		}
	}
	for index, report := range after.reports {
		if report.Section == "tools" || report.Section == "tool_prompt" || report.Section == "phase" {
			t.Errorf("第 %d 次請求仍因 %s 中斷：%+v", index+1, report.Section, report)
		}
	}
	// 同一個 Run 內的思考區塊必須全部保留。上一個 Run 的註記不會帶過來，
	// 那些區塊的前綴因此不同，由轉接層捨棄，不在這裡計算。
	lost := 0
	for index := range after.server.bodies {
		current := index % 4
		if got := thinkingBlocks(after.server.bodies[index]); got < current {
			t.Errorf("第 %d 次請求只保留 %d 個思考區塊，這個 Run 已有 %d 個", index+1, got, current)
		}
		if thinkingBlocks(before.server.bodies[index]) < current {
			lost++
		}
	}
	t.Logf("因工具清單改變而遺失思考區塊的請求：一般 %d/%d，延後載入 0", lost, len(before.server.bodies))
}

// 新主題的工具不直接加入目錄，改以註記告訴模型名稱；用名稱就能載入。
// 之後的 Run 沿用已載入的工具，也會補上該 Server 的操作說明。
func TestDeferredCatalogHintsAndGuidesSmoke(t *testing.T) {
	value := newDeferralRun(t, true, func(request int) (string, string) {
		switch request {
		case 2:
			return findToolsToolName, `{"query":"mcp__erp__tool_29"}`
		case 3:
			return "mcp__erp__tool_29", `{"path":"x"}`
		}
		return "", ""
	})
	value.ask(t, "查詢製令目前狀態")
	value.ask(t, "成本報價數量統計")
	value.ask(t, "整理成一段說明")
	bodies := value.server.bodies
	if len(bodies) != 5 {
		t.Fatalf("請求數 = %d", len(bodies))
	}
	if first := string(bodies[1]); !strings.Contains(first, "尚未載入的工具：") || !strings.Contains(first, "mcp__erp__tool_29、") && !strings.Contains(first, "：mcp__erp__tool_29") {
		t.Fatal("新主題的工具沒有出現在提示註記")
	}
	if strings.Contains(string(bodies[1]), "Server 1 的操作說明") || !strings.Contains(string(bodies[2]), "Server 1 的操作說明") {
		t.Fatal("Server 說明應在工具載入後才附加")
	}
	for index, body := range bodies[2:] {
		if !strings.Contains(string(body), `"tool_reference","tool_name":"mcp__erp__tool_29"`) {
			t.Errorf("第 %d 次請求沒有保留工具引用", index+3)
		}
	}
	if !strings.Contains(string(bodies[4]), "Server 1 的操作說明") {
		t.Error("下一個 Run 沒有補上已載入工具的說明")
	}
}

// 第一則提問沒有對上任何工具時目錄是空的；第二則提到主題後仍以註記提示，不更換工具清單。
func TestDeferredCatalogMayStartEmptySmoke(t *testing.T) {
	value := newDeferralRun(t, true, func(int) (string, string) { return "", "" })
	value.ask(t, "你好")
	value.ask(t, "成本報價數量統計")
	if len(value.reports) != 2 || value.reports[1].Section == "tools" {
		t.Fatalf("第二個 Run 更換了工具清單：%+v", value.reports)
	}
	if first, second := string(value.server.bodies[0]), string(value.server.bodies[1]); strings.Contains(first, "尚未載入的工具：") || !strings.Contains(second, "尚未載入的工具：") {
		t.Fatal("新主題的工具沒有出現在提示註記")
	}
}

// 引用所在的搜尋結果被壓縮掉後，模型看不到定義，工具必須改列入目錄；
// 每次請求都不能引用不存在的工具（由 promptSegments 檢查）。
func TestDeferredToolReturnsToTheCatalogAfterCompactionSmoke(t *testing.T) {
	value := newDeferralRun(t, true, func(request int) (string, string) {
		if request == 1 {
			return findToolsToolName, `{"query":"mcp__erp__tool_29"}`
		}
		if request < 30 {
			return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
		}
		return "", ""
	})
	value.runner.Context.Config.MaxHistoryCharacters = 12_000
	value.ask(t, "查詢製令目前狀態")
	listed, referenced, everReferenced := false, false, false
	for index, body := range value.server.bodies {
		promptSegments(t, body)
		var payload struct {
			Tools []struct {
				Name  string `json:"name"`
				Defer bool   `json:"defer_loading"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		listed = false
		for _, tool := range payload.Tools {
			listed = listed || tool.Name == "mcp__erp__tool_29" && !tool.Defer
		}
		referenced = strings.Contains(string(body), `"tool_name":"mcp__erp__tool_29"`)
		everReferenced = everReferenced || referenced
		if index > 0 && len(payload.Tools) > 0 && listed == referenced {
			t.Fatalf("第 %d 次請求：在目錄 = %v，有引用 = %v", index+1, listed, referenced)
		}
	}
	if !everReferenced || !listed || referenced {
		t.Fatal("情境沒有先引用、再因壓縮改列目錄")
	}
}

// 未開啟、小視窗或其他協定都不得送出延後載入欄位。
func TestDeferredToolsStayOffUnlessSupportedSmoke(t *testing.T) {
	for name, configure := range map[string]func(*promptCacheServer){
		"disabled":     func(s *promptCacheServer) { s.protocol = "claude" },
		"small window": func(s *promptCacheServer) { s.protocol, s.deferTools, s.window = "claude", true, 16_000 },
		"chat":         func(s *promptCacheServer) { s.protocol, s.deferTools = "chat", true },
		"responses":    func(s *promptCacheServer) { s.protocol, s.deferTools = "responses", true },
	} {
		t.Run(name, func(t *testing.T) {
			server := newPromptCacheServer(t, "claude", func(request int) (string, string) {
				if request == 1 {
					return findToolsToolName, `{"query":"庫存 物料"}`
				}
				return "", ""
			})
			configure(server)
			runner, session := promptCacheRunner(t, server)
			useModelCapabilities(runner)
			tools := runner.Tools.(*fakeTools)
			tools.definitions = append(tools.definitions, catalogTools()...)
			if _, err := runner.Run(context.Background(), Input{RunID: "run", Session: session, UserInput: "查詢製令狀態"}, nil); err != nil {
				t.Fatal(err)
			}
			for _, body := range server.bodies {
				if strings.Contains(string(body), "defer_loading") || strings.Contains(string(body), "tool_reference") {
					t.Fatal("送出了延後載入欄位")
				}
			}
		})
	}
}

// 上游拒收延後載入時改為直接列出工具；先前經由引用載入的工具仍可使用，之後的 Run 不再嘗試。
func TestDeferredToolsFallBackWhenRejectedSmoke(t *testing.T) {
	const loaded = "mcp__erp__tool_29"
	for name, accepted := range map[string]int{"first request": 0, "after a tool was loaded": 2} {
		t.Run(name, func(t *testing.T) {
			rejected, answered := 0, 0
			value := newDeferralRun(t, true, func(int) (string, string) {
				answered++
				switch answered {
				case 1:
					return findToolsToolName, `{"query":"` + loaded + `"}`
				case 2, 3:
					return loaded, fmt.Sprintf(`{"path":"%d"}`, answered)
				}
				return "", ""
			})
			value.server.reject = func(body string) string {
				if answered < accepted || !strings.Contains(body, "defer_loading") {
					return ""
				}
				rejected++
				return "tools.12.custom.defer_loading: Extra inputs are not permitted"
			}
			value.ask(t, "查詢製令目前狀態")
			value.ask(t, "成本報價數量統計")
			if rejected != 1 {
				t.Fatalf("送出 %d 次會被拒收的請求，預期 1", rejected)
			}
			bodies := value.server.bodies
			if len(bodies) != 6 {
				t.Fatalf("請求數 = %d，預期 6", len(bodies))
			}
			for index, body := range bodies[accepted+1:] {
				if strings.Contains(string(body), "defer_loading") || strings.Contains(string(body), "tool_reference") {
					t.Errorf("拒收後的第 %d 次請求仍使用延後載入", index+1)
				}
			}
			var last struct{ Tools []struct{ Name string } }
			if err := json.Unmarshal(bodies[4], &last); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(last.Tools, func(tool struct{ Name string }) bool { return tool.Name == loaded }) {
				t.Error("已載入的工具沒有列入清單")
			}
		})
	}
}

func TestToolReferencesSurviveTranscriptReload(t *testing.T) {
	var reloaded domain.Message
	encoded, _ := json.Marshal(domain.Message{Role: "tool", ToolName: findToolsToolName, ToolCallID: "c1", Metadata: map[string]any{"tools": []string{"a", "b"}}})
	if err := json.Unmarshal(encoded, &reloaded); err != nil {
		t.Fatal(err)
	}
	failed := domain.Message{Role: "tool", ToolName: findToolsToolName, ToolCallID: "c2", IsError: true, Metadata: map[string]any{"tools": []string{"x"}}}
	other := domain.Message{Role: "tool", ToolName: "file_read", ToolCallID: "c3", Metadata: map[string]any{"tools": []string{"x"}}}
	if got := toolReferences([]domain.Message{reloaded, failed, other}); len(got) != 1 || strings.Join(got["c1"], ",") != "a,b" {
		t.Fatalf("references = %v", got)
	}
}
