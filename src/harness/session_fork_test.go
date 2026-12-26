package harness

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// 目錄範圍排在歷史之前。目錄改變時沿用原本的開頭，以註記說明新的範圍；歷史本來就無法重用時才更新開頭。
func TestScopeChangesKeepThePromptPrefix(t *testing.T) {
	model := &scriptedModel{responses: []domain.ModelResponse{textAnswer("一"), textAnswer("二"), textAnswer("三"), textAnswer("四"), textAnswer("五"), textAnswer("六")}}
	sessions := newMemorySessions(testSession())
	runner := newTestRunner(sessions, model, &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}})
	for run, step := range []struct {
		root, model, scope string
		notes              []string
	}{
		{"/a", "m1", "/a", nil},
		{"/b", "m1", "/a", []string{`["/b"]`}},
		{"/b", "m1", "/a", []string{`["/b"]`}},
		{"/a", "m1", "/a", []string{`["/b"]`, "已恢復為開頭所列"}},
		{"/c", "m1", "/a", []string{`["/b"]`, "已恢復為開頭所列", `["/c"]`}},
		{"/c", "m2", "/c", nil},
	} {
		session := testSession()
		session.Metadata = map[string]any{"sandbox_roots": []string{step.root}}
		session.Model = step.model
		if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: "問題"}, nil); err != nil {
			t.Fatal(err)
		}
		request := model.requests[len(model.requests)-1]
		if !strings.Contains(request.ContextPrompt, `["`+step.scope+`"]`) {
			t.Fatalf("第 %d 次的開頭 = %s", run+1, request.ContextPrompt)
		}
		var notes []string
		for _, message := range request.History {
			if strings.Contains(message.Content, "可用的目錄") {
				notes = append(notes, message.Content)
			}
		}
		if len(notes) != len(step.notes) {
			t.Fatalf("第 %d 次有 %d 則說明：%q", run+1, len(notes), notes)
		}
		for index, want := range step.notes {
			if !strings.Contains(notes[index], want) {
				t.Errorf("第 %d 次的說明 %q 沒有 %s", run+1, notes[index], want)
			}
		}
	}
	assertRequestsExtend(t, model.requests[:5])
}

// 從較早的回答建立的分支不帶入之後才取回的工具；原本的對話仍保留它們。
func TestForkLeavesLaterToolsBehind(t *testing.T) {
	for _, mode := range []ToolCallMode{ToolCallModeNative, ToolCallModeInstruction} {
		t.Run(string(mode), func(t *testing.T) {
			call := nativeCall
			if mode == ToolCallModeInstruction {
				call = textToolCall
			}
			model := &scriptedModel{responses: []domain.ModelResponse{
				call(findToolsToolName, map[string]any{"query": "mcp__erp__tool_05"}), textAnswer("第一個答案"),
				call(findToolsToolName, map[string]any{"query": "mcp__erp__tool_16"}), textAnswer("第二個答案"),
				textAnswer("分支的答案"), textAnswer("第三個答案"),
			}}
			source := testSession()
			sessions := newMemorySessions(source)
			tools := &fakeTools{definitions: append([]domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, catalogTools()...)}
			runner := newTestRunner(sessions, model, tools)
			runner.ToolCallMode, runner.Budget.MaxTurns = mode, 8
			runner.Context.Capabilities = addedToolsCapabilities{}
			run := 0
			ask := func(session domain.Session) domain.ModelRequest {
				t.Helper()
				run++
				if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: "你好"}, nil); err != nil {
					t.Fatal(err)
				}
				return model.requests[len(model.requests)-1]
			}
			first := ask(source)
			cut := len(sessions.entries)
			second := ask(source)

			forked := source
			forked.ID = "session_forked"
			branch := &memorySessions{session: forked, sequence: sessions.sequence, entries: slices.Clone(sessions.entries[:cut])}
			runner.Sessions, runner.Context.Sessions = branch, branch
			runner.ForkConversation(context.Background(), source.ID, forked)
			branch.promptState = nil // 沒有保存到檔案時（例如記憶體專案），由記憶體接續。
			third := ask(forked)
			assertRequestsExtend(t, []domain.ModelRequest{first, third})
			assertTools := func(name string, request domain.ModelRequest, want ...string) {
				t.Helper()
				text := request.ToolPrompt
				for _, definition := range requestDefinitions(request) {
					text += "\n" + definition.Name
				}
				for _, message := range request.History {
					if strings.Contains(message.Content, "<harness_note>") {
						text += message.Content
					}
				}
				for _, tool := range []string{"mcp__erp__tool_05", "mcp__erp__tool_16"} {
					if strings.Contains(text, tool) != slices.Contains(want, tool) {
						t.Errorf("%s提供 %s = %v", name, tool, !slices.Contains(want, tool))
					}
				}
			}
			assertTools("分支", third, "mcp__erp__tool_05")
			if strings.Contains(requestText(third), "已改列在工具目錄") {
				t.Error("分支說明先前取回的工具已移除")
			}

			runner.Sessions, runner.Context.Sessions = sessions, sessions
			fourth := ask(source)
			assertRequestsExtend(t, []domain.ModelRequest{second, fourth})
			assertTools("來源", fourth, "mcp__erp__tool_05", "mcp__erp__tool_16")
		})
	}
}
