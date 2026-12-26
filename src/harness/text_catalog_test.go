package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// textOnlyModel 模擬拒收原生工具的上游；rejected 是被拒收的請求數，不會進入上游的快取。
type textOnlyModel struct {
	*scriptedModel
	rejected int
}

func (m *textOnlyModel) Stream(ctx context.Context, request domain.ModelRequest, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	if len(request.Tools) > 0 {
		m.rejected++
		return domain.ModelResponse{}, domain.ErrNativeToolsUnavailable
	}
	return m.scriptedModel.Stream(ctx, request, sink)
}

func textToolCall(name string, input map[string]any) domain.ModelResponse {
	encoded, _ := json.Marshal(map[string]any{"type": "tool_use", "tool": name, "input": input})
	return domain.ModelResponse{Content: string(encoded), Usage: domain.Usage{InputTokens: 100_000, CacheReadTokens: 90_000}}
}

func textAnswer(content string) domain.ModelResponse {
	return domain.ModelResponse{Content: content, Usage: domain.Usage{InputTokens: 100_000, CacheReadTokens: 90_000}}
}

func requestText(request domain.ModelRequest) string {
	texts := []string{request.SystemPrompt, request.HostPrompt, request.ToolPrompt, request.PhasePrompt, request.ContextPrompt}
	for _, message := range request.History {
		texts = append(texts, message.Content)
	}
	return strings.Join(append(texts, request.UserPrompt), "\n")
}

func assertRequestsExtend(t *testing.T, requests []domain.ModelRequest) {
	t.Helper()
	for index := 1; index < len(requests); index++ {
		if report := comparePromptPrefix(fingerprintRequest(requests[index-1]), fingerprintRequest(requests[index])); report.Status != prefixExtended {
			t.Fatalf("第 %d 次請求無法重用上一次：%+v", index+1, report)
		}
	}
}

// 文字工具協定的目錄寫在提示開頭。之後才取得的工具以註記提供完整定義，下一個 Run 與重新啟動後也維持不變。
func TestTextToolsKeepTheCatalog(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprintf("known=%v", known), func(t *testing.T) {
			find := func(name string) domain.ModelResponse {
				return textToolCall(findToolsToolName, map[string]any{"query": name})
			}
			scripted := &scriptedModel{responses: []domain.ModelResponse{
				textToolCall("file_read", map[string]any{"path": "a"}), find("mcp__erp__tool_05"), textToolCall("mcp__erp__tool_05", map[string]any{"path": "b"}), textAnswer("第一個答案"),
				find("mcp__erp__tool_09"), textAnswer("第二個答案"),
				textToolCall("mcp__erp__tool_09", map[string]any{"path": "c"}), textAnswer("第三個答案"),
			}}
			model := &textOnlyModel{scriptedModel: scripted}
			sessions := newMemorySessions(testSession())
			executed := map[string]string{}
			tools := &fakeTools{definitions: append([]domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, catalogTools()...),
				execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
					executed[call.Name] = call.ExpectedContractID
					return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
				}}
			start := func() *Runner {
				runner := newTestRunner(sessions, scripted, tools)
				runner.Model, runner.Context.Model = model, model
				runner.ToolCallMode, runner.Budget.MaxTurns = ToolCallModeNative, 8
				capabilities := domain.ModelCapabilities{ContextWindow: 1_000_000}
				if known {
					capabilities.TextToolThinking = []string{"high"}
				}
				runner.Context.Capabilities = &fakeCapabilities{capabilities: capabilities}
				return runner
			}
			ask := func(runner *Runner, run int, question string) {
				t.Helper()
				if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: testSession(), UserInput: question, ThinkingMode: "high"}, nil); err != nil {
					t.Fatal(err)
				}
			}
			first := start()
			ask(first, 0, "你好")
			ask(first, 1, "你好")
			second := start() // 重新啟動後由保存的狀態接續。
			ask(second, 2, "你好")

			requests := scripted.requests
			if want := map[bool]int{true: 0, false: 3}[known]; model.rejected != want {
				t.Errorf("被拒收的請求 = %d，應為 %d", model.rejected, want)
			}
			if len(requests) != 8 {
				t.Fatalf("requests = %d", len(requests))
			}
			assertRequestsExtend(t, requests)
			for index, name := range map[int]string{2: "mcp__erp__tool_05", 5: "mcp__erp__tool_09"} {
				if strings.Contains(requests[index-1].ToolPrompt, name) {
					t.Fatalf("目錄一開始就有 %s，測試沒有涵蓋新增的工具", name)
				}
				if note := lastNoteWith(requests[index], "新增的可用工具"); !strings.Contains(note, `"name":"`+name+`"`) || !strings.Contains(note, `"input_schema"`) {
					t.Errorf("第 %d 次請求沒有附上 %s 的定義：%q", index+1, name, note)
				}
				if executed[name] == "" {
					t.Errorf("%s 沒有以模型看過的契約執行：%v", name, executed)
				}
			}
			if strings.Contains(requestText(requests[7]), "tool_protocol_repair") {
				t.Error("新增的工具被當成格式錯誤")
			}
		})
	}
}

func lastNoteWith(request domain.ModelRequest, text string) string {
	for index := len(request.History) - 1; index >= 0; index-- {
		if content := request.History[index].Content; strings.Contains(content, text) {
			return content
		}
	}
	return ""
}

func TestSplitTextCatalog(t *testing.T) {
	definition := func(name string) domain.ToolDefinition {
		return domain.ToolDefinition{Name: name, Description: "說明"}
	}
	active := []domain.ToolDefinition{definition("a"), definition("b"), definition("c")}
	large := append(slices.Clone(active[:2]), domain.ToolDefinition{Name: "c", Description: strings.Repeat("說明", 5_000)})
	runner := &Runner{Context: &ContextManager{}}
	for name, tc := range map[string]struct {
		listed      []string
		active      []domain.ToolDefinition
		recomputed  int
		kept, added string
	}{
		"沒有變動":    {[]string{"a", "b", "c"}, active, 10_000, "a,b,c", ""},
		"新增的工具":   {[]string{"a", "b"}, active, 10_000, "a,b", "c"},
		"插在中間":    {[]string{"a", "c"}, active, 10_000, "a,c", "b"},
		"沒有先前的目錄": {nil, active, 10_000, "a,b,c", ""},
		"目錄需要移除":  {[]string{"a", "b", "x"}, active, 10_000, "a,b,c", ""},
		"定義比重算還多": {[]string{"a", "b"}, large, 10_000, "a,b,c", ""},
		"還沒有歷史":   {[]string{"a", "b"}, active, 0, "a,b,c", ""},
	} {
		kept, added := runner.splitTextCatalog(tc.listed, tc.active, tc.recomputed)
		if got := strings.Join(definitionNames(kept), ","); got != tc.kept {
			t.Errorf("%s：目錄 = %s，應為 %s", name, got, tc.kept)
		}
		if got := strings.Join(definitionNames(added), ","); got != tc.added {
			t.Errorf("%s：註記 = %s，應為 %s", name, got, tc.added)
		}
	}
}

// 停止副作用時，文字工具協定同樣保留目錄；寫入指令要由執行端說明原因，不能當成格式錯誤要求修正。
func TestStoppedSideEffectsKeepTheTextCatalog(t *testing.T) {
	edit := func(path string) domain.ModelResponse {
		return textToolCall("file_edit", map[string]any{"path": path})
	}
	model := &scriptedModel{responses: []domain.ModelResponse{edit("a"), edit("a"), edit("b"), textAnswer("完成。")}}
	var executed int
	runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{definitions: repeatGuardDefinitions, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		executed++
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
	}})
	runner.Budget.MaxTurns = 8
	runner.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 1_000_000, TextToolThinking: []string{""}}}
	if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "修改檔案"}, nil); err != nil {
		t.Fatal(err)
	}
	if executed != 1 || len(model.requests) != 4 {
		t.Fatalf("執行 %d 次、請求 %d 次", executed, len(model.requests))
	}
	assertRequestsExtend(t, model.requests)
	last := requestText(model.requests[3])
	if !strings.Contains(last, "已停止新的副作用操作") || strings.Contains(last, "tool_protocol_repair") {
		t.Error("拒絕寫入時沒有說明原因，或當成格式錯誤")
	}
}

// 執行途中才被拒收原生工具時，改用文字工具協定的下一輪仍要帶上這一輪的指示，而且只帶一份。
func TestRejectedNativeToolsKeepTheDirective(t *testing.T) {
	read := domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: "c1", Name: "file_read", Arguments: map[string]any{"path": "a"}}}}
	model := &scriptedModel{
		responses: []domain.ModelResponse{read, textAnswer("完成。"), {}, textAnswer("無法讀取檔案。")},
		errors:    []error{nil, nil, domain.ErrNativeToolsUnavailable},
	}
	runner := newTestRunner(newMemorySessions(testSession()), model, &fakeTools{definitions: repeatGuardDefinitions, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "找不到檔案", IsError: true}, nil
	}})
	runner.ToolCallMode, runner.Budget.MaxTurns, runner.MaxCompletionChecks = ToolCallModeNative, 8, 1
	if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "讀取檔案"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(model.requests) != 4 || len(model.requests[2].Tools) == 0 || len(model.requests[3].Tools) != 0 {
		t.Fatalf("沒有改用文字工具協定：requests = %d", len(model.requests))
	}
	for index, request := range model.requests[2:] {
		if count := strings.Count(requestText(request), "你剛才給出了最終回覆"); count != 1 {
			t.Errorf("第 %d 次請求的完成度追問 = %d 份，應為 1 份", index+3, count)
		}
	}
}
