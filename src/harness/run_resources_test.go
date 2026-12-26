package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"io"
	"slices"
	"testing"
)

type closeFunc func()

func (f closeFunc) Close() error { f(); return nil }

// 不論 Run 如何結束，工具留下的背景程序都要在記錄 Run 結束之前釋放。
func TestRunReleasesToolResources(t *testing.T) {
	for _, ending := range []string{"completed", "canceled", "panic"} {
		t.Run(ending, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sessions := &memorySessions{}
			var recorded []string
			closed := 0
			tools := &fakeTools{
				definitions: []domain.ToolDefinition{{Name: "shell_exec", RequiresPermission: true, InputSchema: map[string]any{"type": "object"}}},
				execute: func(ctx context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
					ports.RunResourcesFrom(ctx).Load("key", func() io.Closer {
						return closeFunc(func() { closed++; recorded = sessions.entryTypes() })
					})
					return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
				},
			}
			model := &scriptedModel{responses: []domain.ModelResponse{
				{ToolCalls: []domain.ToolCall{{ID: "call", Name: "shell_exec", Arguments: map[string]any{"command": "x"}}}},
				{Content: "完成"},
			}}
			model.onStream = func(turn int) {
				if turn == 0 {
					return
				}
				if closed != 0 {
					t.Error("Run 仍在進行時不應釋放")
				}
				switch ending {
				case "canceled":
					cancel()
				case "panic":
					panic("測試")
				}
			}
			func() {
				defer func() { _ = recover() }()
				_, _ = newTestRunner(sessions, model, tools).Run(ctx, Input{Session: testSession(), UserInput: "執行"}, func(domain.EngineEvent) error { return nil })
			}()
			if closed != 1 || slices.Contains(recorded, domain.SessionEntryOperationFinished) {
				t.Errorf("釋放 %d 次，當時的紀錄 %v", closed, recorded)
			}
		})
	}
}

// 停止伺服器後以相同命令重新啟動是正常操作；一般命令維持原本的重複判斷。
func TestLoopGuardAllowsRestartingBackgroundCommand(t *testing.T) {
	guard := newToolLoopGuard([]domain.ToolDefinition{{Name: "shell_exec"}})
	for _, background := range []bool{true, false} {
		call := domain.ToolCall{ID: "call", Name: "shell_exec", Arguments: map[string]any{"command": "npm run dev", "background": background}}
		guard.observe(call, domain.ToolExecution{Content: "ok"})
		if _, refused := guard.before(call); refused == background {
			t.Errorf("background=%t 時 refused=%t", background, refused)
		}
	}
}

// 小視窗在啟動背景命令之前不公開 shell_job；較大的視窗固定公開，工具目錄從頭到尾一致。
func TestShellJobCatalogFollowsWindow(t *testing.T) {
	for _, test := range []struct {
		window int
		want   []bool
	}{{8192, []bool{false, false, true}}, {200_000, []bool{true, true, true}}} {
		session := testSession()
		session.ProviderID, session.Model = "p", "m"
		call := func(id string, arguments map[string]any) domain.ModelResponse {
			return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: "shell_exec", Arguments: arguments}}}
		}
		model := &scriptedModel{responses: []domain.ModelResponse{
			call("a", map[string]any{"command": "ls"}),
			call("b", map[string]any{"command": "npm run dev", "background": true}),
			{Content: "完成"},
		}}
		runner := newTestRunner(newMemorySessions(session), model, &fakeTools{definitions: []domain.ToolDefinition{
			{Name: "shell_exec", RequiresPermission: true, InputSchema: map[string]any{"type": "object"}},
			{Name: domain.ShellJobToolName, ReadOnly: true, RequiresPermission: true, InputSchema: map[string]any{"type": "object"}},
		}})
		runner.Context.Capabilities = fixedWindow(test.window)
		if _, err := runner.Run(t.Context(), Input{Session: session, UserInput: "啟動伺服器"}, nil); err != nil {
			t.Fatal(err)
		}
		var got []bool
		for _, request := range model.requests {
			got = append(got, slices.ContainsFunc(request.Tools, func(definition domain.ToolDefinition) bool { return definition.Name == domain.ShellJobToolName }))
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("視窗 %d：%v，應為 %v", test.window, got, test.want)
		}
	}
}
