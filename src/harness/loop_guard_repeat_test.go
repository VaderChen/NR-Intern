package harness

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"strings"
	"testing"
)

var repeatGuardDefinitions = []domain.ToolDefinition{
	{Name: systemShellToolName},
	{Name: "mcp__orders__create"},
	{Name: "file_edit", Capabilities: []string{"atomic-replace"}},
	{Name: "file_read", ReadOnly: true},
}

func repeatCall(name, value string) domain.ToolCall {
	key := map[string]string{systemShellToolName: "command", "file_edit": "path"}[name]
	if key == "" {
		key = "id"
	}
	return domain.ToolCall{ID: "call_" + value, Name: name, Arguments: map[string]any{key: value}}
}

// 長任務再看一次進度就停用所有寫入工具，模型只能用唯讀工具繞路直到回合耗盡。
// 第一次重複只略過，其他工具仍要能繼續；重複的操作本身任何時候都不執行。
func TestRepeatedShellCommandDoesNotStopTheRun(t *testing.T) {
	status := map[string]any{"command": "git status"}
	call := func(id, name string, arguments map[string]any) domain.ModelResponse {
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: name, Arguments: arguments}}}
	}
	sessions := newMemorySessions(testSession())
	model := &scriptedModel{responses: []domain.ModelResponse{
		call("c1", systemShellToolName, status),
		call("c2", systemShellToolName, status),
		call("c3", systemShellToolName, map[string]any{"command": "make"}),
		call("c4", systemShellToolName, status),
		{Content: "完成。"},
	}}
	var executed []string
	tools := &fakeTools{definitions: repeatGuardDefinitions, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		executed = append(executed, call.ID)
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
	}}
	runner := newTestRunner(sessions, model, tools)
	runner.Budget.MaxTurns = 8
	if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "檢查進度並建置"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(executed, ","); got != "c1,c3" {
		t.Fatalf("實際執行 %s，重複的指令不可執行，不同的指令要能繼續", got)
	}
	if len(model.requests) != 5 {
		t.Fatalf("requests = %d", len(model.requests))
	}
	if after := model.requests[2]; !definitionNamed(after.Tools, systemShellToolName) || strings.Contains(steeringText(after), "停止新的副作用操作") {
		t.Fatal("第一次重複就停用了寫入工具")
	} else if last := after.History[len(after.History)-1]; !strings.Contains(last.Content, "這次沒有執行") {
		t.Fatalf("沒有說明指令未執行：%q", last.Content)
	}
	if after := model.requests[4]; definitionNamed(after.Tools, systemShellToolName) || !definitionNamed(after.Tools, "file_read") {
		t.Fatal("再次重複後沒有停止副作用，或唯讀工具也被移除")
	}
}

func TestShellCommandMayRepeatAfterFileChange(t *testing.T) {
	succeed := func(guard *toolLoopGuard, call domain.ToolCall) {
		t.Helper()
		if result, skipped := guard.before(call); skipped {
			t.Fatalf("%s 被略過：%s", call.ID, result.Content)
		}
		guard.observe(call, domain.ToolExecution{Content: "ok"})
	}
	skipped := func(guard *toolLoopGuard, call domain.ToolCall) bool {
		_, skip := guard.before(call)
		return skip
	}
	test, order := repeatCall(systemShellToolName, "go test"), repeatCall("mcp__orders__create", "A1")

	guard := newToolLoopGuard(repeatGuardDefinitions)
	succeed(guard, test)
	succeed(guard, order)
	// 每次改過檔案都能重跑同一個測試，先前被略過的次數也重新計算。
	for round := range 3 {
		if !skipped(guard, test) {
			t.Fatal("沒有變更時重複執行了指令")
		}
		succeed(guard, repeatCall("file_edit", fmt.Sprintf("%d.go", round)))
		succeed(guard, test)
	}
	if reason := guard.reason(); reason != "" {
		t.Fatalf("修改與測試交替進行卻被停止：%s", reason)
	}
	// 本機檔案變更與遠端操作無關，不可重送。
	if !skipped(guard, order) || guard.reason() != "" {
		t.Fatal("MCP 操作被重送，或第一次重複就停止")
	}
	if !skipped(guard, order) || guard.reason() == "" {
		t.Fatal("第二次重複沒有停止")
	}

	// 檔案修改失敗不算變更。
	guard = newToolLoopGuard(repeatGuardDefinitions)
	succeed(guard, test)
	guard.observe(repeatCall("file_edit", "a.go"), domain.ToolExecution{Content: "找不到文字", IsError: true})
	if !skipped(guard, test) {
		t.Fatal("修改失敗後仍重跑了指令")
	}
	// 目標明確的檔案操作重複時維持直接停止。
	edit := repeatCall("file_edit", "b.go")
	succeed(guard, edit)
	if !skipped(guard, edit) || guard.reason() == "" {
		t.Fatal("重複的檔案修改沒有停止")
	}
}

// 上游能重用開頭時，停止副作用不可更換工具清單：移除與加回各會讓整段歷史重新計算一次。
// 停止的是執行；模型仍持續呼叫寫入工具時才移除，避免一直嘗試到回合耗盡。
func TestStoppedSideEffectsKeepTheCachedCatalog(t *testing.T) {
	edit := func(id, path string) domain.ModelResponse {
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: "file_edit", Arguments: map[string]any{"path": path}}}}
	}
	for _, cached := range []int{0, 90_000} {
		responses := []domain.ModelResponse{edit("c1", "a"), edit("c2", "a"), edit("c3", "b"), edit("c4", "c"), edit("c5", "d"), {Content: "完成。"}}
		for index := range responses {
			responses[index].Usage = domain.Usage{InputTokens: 100_000, CacheReadTokens: cached}
		}
		sessions := newMemorySessions(testSession())
		model := &scriptedModel{responses: responses}
		var executed []string
		runner := newTestRunner(sessions, model, &fakeTools{definitions: repeatGuardDefinitions, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			executed = append(executed, call.ID)
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
		}})
		runner.ToolCallMode, runner.Budget.MaxTurns = ToolCallModeNative, 8
		runner.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{ContextWindow: 1_000_000}}
		var usable []string
		if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "修改檔案"}, func(event domain.EngineEvent) error {
			if event.Type == "turn.start" {
				usable = append(usable, fmt.Sprint(event.Payload["available_tools"]))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(executed, ","); got != "c1" {
			t.Fatalf("cached=%d：停止後仍執行了 %s", cached, got)
		}
		if len(model.requests) != 6 || len(usable) != 6 {
			t.Fatalf("cached=%d：requests = %d", cached, len(model.requests))
		}
		if usable[2] != "[file_read]" {
			t.Errorf("cached=%d：事件回報的可用工具 = %s", cached, usable[2])
		}
		for index, request := range model.requests {
			// 第 3 次請求起已停止副作用；c3 到 c5 被拒絕三次後才移除。
			want := index < 2 || cached > 0 && index < 5
			if got := definitionNamed(request.Tools, "file_edit"); got != want {
				t.Errorf("cached=%d：第 %d 次請求列出寫入工具 = %v，應為 %v", cached, index+1, got, want)
			}
			if index == 0 || !want {
				continue
			}
			if report := comparePromptPrefix(fingerprintRequest(model.requests[index-1]), fingerprintRequest(request)); report.Status != prefixExtended {
				t.Errorf("cached=%d：第 %d 次請求無法重用上一次：%+v", cached, index+1, report)
			}
		}
		stopped := model.requests[2]
		if listed := strings.Contains(steeringText(stopped), "雖然仍列在工具清單中"); listed != (cached > 0) {
			t.Errorf("cached=%d：註記沒有說明工具清單的狀態", cached)
		}
		last := model.requests[3].History
		if content := last[len(last)-1].Content; cached > 0 && !strings.Contains(content, "已停止新的副作用操作") {
			t.Errorf("拒絕時沒有說明原因：%q", content)
		}
	}
}
