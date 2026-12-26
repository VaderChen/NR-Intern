package harness

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

// prefixReports 執行多個 Run，並收集每次請求隨 turn.usage 送出的比對結果。
func prefixReports(t *testing.T, protocol string, questions []string, toolCall func(int) (string, string)) (*promptCacheServer, []promptPrefixReport) {
	t.Helper()
	server := newPromptCacheServer(t, protocol, toolCall)
	runner, session := promptCacheRunner(t, server)
	tools := runner.Tools.(*fakeTools)
	tools.definitions = append(tools.definitions, catalogTools()...)
	var reports []promptPrefixReport
	for run, question := range questions {
		_, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: question}, func(event domain.EngineEvent) error {
			if event.Type != "turn.usage" {
				return nil
			}
			var payload struct {
				Prefix promptPrefixReport `json:"prompt_prefix"`
			}
			encoded, _ := json.Marshal(event.Payload)
			if err := json.Unmarshal(encoded, &payload); err != nil {
				return err
			}
			reports = append(reports, payload.Prefix)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return server, reports
}

// 診斷若與實際送出的內容不一致，只會把人帶往錯的方向。這裡逐次與上線的本文核對：
// 回報 extended 時，上一次請求必須真的是這次的開頭，反之亦然。
func TestPromptPrefixReportMatchesTheWireSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			server, reports := prefixReports(t, protocol,
				[]string{"查詢製令目前狀態", "再列出製令明細", "部門人員明細", "製令狀態最後確認"},
				func(request int) (string, string) {
					switch request % 5 {
					case 0:
						return "", ""
					case 3:
						return findToolsToolName, fmt.Sprintf(`{"query":%q}`, []string{"庫存 物料", "出貨 訂單", "採購 供應商", "成本 報價"}[request/5%4])
					}
					return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
				})
			if len(reports) != len(server.bodies) || reports[0].Status != prefixFirst {
				t.Fatalf("%d reports for %d requests, first = %+v", len(reports), len(server.bodies), reports[0])
			}
			previous, _ := promptSegments(t, server.bodies[0])
			seen := map[string]int{}
			for index := 1; index < len(reports); index++ {
				current, _ := promptSegments(t, server.bodies[index])
				extended := len(current) >= len(previous) && slices.Equal(previous, current[:len(previous)])
				if extended != (reports[index].Status == prefixExtended) {
					t.Errorf("request %d: wire extended = %v, report = %+v", index+1, extended, reports[index])
				}
				if section := reports[index].Section; section != "" {
					seen[section]++
				}
				if reports[index].Section == "tools" && len(reports[index].ToolsAdded) == 0 {
					t.Errorf("request %d does not name the tools that broke the prefix: %+v", index+1, reports[index])
				}
				previous = current
			}
			if seen["tools"] == 0 {
				t.Fatalf("scenario never revealed a tool: %v", seen)
			}
			t.Logf("中斷原因：%v，共 %d 次請求", seen, len(reports))
		})
	}
}

func TestComparePromptPrefixNamesTheEarliestChange(t *testing.T) {
	base := domain.ModelRequest{
		ProviderID: "p", Model: "m", SystemPrompt: "s", HostPrompt: "h", PhasePrompt: "f", ContextPrompt: "c",
		Tools:   []domain.ToolDefinition{{Name: "a", ContractID: "1"}, {Name: "b", ContractID: "1"}},
		History: []domain.Message{{Role: "user", Content: "一"}, {Role: "assistant", Content: "二"}},
	}
	for name, test := range map[string]struct {
		change func(*domain.ModelRequest)
		want   promptPrefixReport
	}{
		"nothing": {func(*domain.ModelRequest) {}, promptPrefixReport{Status: prefixExtended, ReusedMessages: 2}},
		"append": {func(r *domain.ModelRequest) { r.UserPrompt = "三" },
			promptPrefixReport{Status: prefixExtended, ReusedMessages: 2}},
		"model": {func(r *domain.ModelRequest) { r.Model = "n"; r.Tools = nil }, promptPrefixReport{Status: prefixChanged, Section: "model"}},
		"tools before phase": {func(r *domain.ModelRequest) {
			r.PhasePrompt = "x"
			r.Tools = []domain.ToolDefinition{{Name: "b", ContractID: "2"}, {Name: "c", ContractID: "1"}}
		}, promptPrefixReport{Status: prefixChanged, Section: "tools", ToolsAdded: []string{"c"}, ToolsRemoved: []string{"a"}, ToolsChanged: []string{"b"}}},
		"phase":      {func(r *domain.ModelRequest) { r.PhasePrompt = "x" }, promptPrefixReport{Status: prefixChanged, Section: "phase"}},
		"rewritten":  {func(r *domain.ModelRequest) { r.History[1].Content = "x" }, promptPrefixReport{Status: prefixChanged, Section: "history", ReusedMessages: 1}},
		"compaction": {func(r *domain.ModelRequest) { r.History = r.History[1:] }, promptPrefixReport{Status: prefixChanged, Section: "history"}},
	} {
		changed := base
		changed.History = slices.Clone(base.History)
		test.change(&changed)
		test.want.PreviousMessages = 2
		if got := comparePromptPrefix(fingerprintRequest(base), fingerprintRequest(changed)); fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", test.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, test.want)
		}
	}
}
