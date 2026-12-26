package harness

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	toolapi "AgenticService/src/tools"
	native "AgenticService/src/tools/native/files"
	plansnative "AgenticService/src/tools/native/plans"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSmokeBoundedFileRecoveryContinuesAcrossSteps(t *testing.T) {
	root := t.TempDir()
	write := native.NewWriteTool(4096)
	edit := native.NewEditTool(8192)
	call := func(id, name string, args map[string]any) domain.ModelResponse {
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	// 一段已完整生成的編輯超過分段目標；仍須接續骨架並執行後面的收尾操作。
	body := "<body>" + strings.Repeat("棋", 1229) + "</body>"
	model := &scriptedModel{responses: []domain.ModelResponse{
		{StopReason: "length"},
		call("create", "file_write", map[string]any{"path": "page.html", "content": "<html><!--NEXT--></html>"}),
		call("part1", "file_edit", map[string]any{"path": "page.html", "old_text": "<!--NEXT-->", "new_text": body + "<!--NEXT-->", "expected_replacements": 1}),
		call("finish", "file_edit", map[string]any{"path": "page.html", "old_text": "<!--NEXT-->", "new_text": "", "expected_replacements": 1}),
		{Content: "完成"},
	}}
	calls := 0
	tools := &fakeTools{definitions: []domain.ToolDefinition{write.Definition(), edit.Definition()}, execute: func(ctx context.Context, s domain.Session, c domain.ToolCall) (domain.ToolExecution, error) {
		calls++
		i := toolapi.Invocation{Session: s, Call: c, WorkspaceRoot: root}
		if c.Name == "file_write" {
			return write.Execute(ctx, i, nil)
		}
		return edit.Execute(ctx, i, nil)
	}}
	runner := newTestRunner(newMemorySessions(testSession()), model, tools)
	runner.ToolCallMode = ToolCallModeNative
	runner.Budget.MaxTurns = 8
	_, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "建立 HTML"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "<html>"+body+"</html>" || calls != 3 {
		t.Fatalf("data=%q calls=%d", data, calls)
	}
	for _, request := range model.requests[1:] {
		// 規則以註記附在歷史裡，固定指示才不會因為截斷而改變。
		if !slices.ContainsFunc(request.History, func(message domain.Message) bool { return strings.Contains(message.Content, "每段以 1000") }) {
			t.Fatal("分段策略未跨回合保留")
		}
	}
}

func TestSmokeSmallModelPlanRecoversFromSeparateTruncations(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	session := testSession()
	sessions := newMemorySessions(session)
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runtime := map[string]toolapi.NativeTool{}
	tools := &fakeTools{}
	for _, tool := range []toolapi.NativeTool{plansnative.NewCreateTool(plans), plansnative.NewUpdateStepTool(plans, sessions), native.NewWriteTool(4096), native.NewReadTool(4096)} {
		d := tool.Definition()
		runtime[d.Name] = tool
		tools.definitions = append(tools.definitions, d)
	}
	writes := 0
	tools.execute = func(ctx context.Context, s domain.Session, c domain.ToolCall) (domain.ToolExecution, error) {
		if c.Name == "file_write" {
			writes++
		}
		return runtime[c.Name].Execute(ctx, toolapi.Invocation{Session: s, Call: c, WorkspaceRoot: root}, nil)
	}
	call := func(id, name string, args map[string]any) domain.ModelResponse {
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	update := func(status string) domain.ModelResponse {
		return call(status, "plan_step_update", map[string]any{"status": status})
	}
	model := &scriptedModel{responses: []domain.ModelResponse{
		{StopReason: "tool_arguments_incomplete"},
		call("plan", "plan_create", map[string]any{"title": "分段工作", "steps": []any{map[string]any{"title": "建立檔案", "verification": "讀回內容"}}}),
		update("in_progress"),
		call("write", "file_write", map[string]any{"path": "page.html", "content": "<p>完成</p>"}),
		{StopReason: "length"},
		update("verifying"),
		call("read", "file_read", map[string]any{"path": "page.html"}),
		update("completed"),
		{Content: "已讀回檔案。"},
	}}
	model.onStream = func(turn int) {
		if turn == 1 && (len(model.requests[turn].Tools) != 2 || definitionNamed(model.requests[turn].Tools, "file_write")) {
			t.Fatal("建立計畫前不應公開寫入工具")
		}
		if turn < 2 || turn >= len(model.responses) {
			return
		}
		ps, err := plans.List(ctx, session.ID)
		if err != nil || len(ps) != 1 {
			t.Fatalf("plan count=%d err=%v", len(ps), err)
		}
		if turn == 5 {
			cp := ps[0].Steps[0].Checkpoint
			if cp == nil || cp.ToolCallID != "write" || len(cp.SHA256) != 64 || !strings.Contains(steeringText(model.requests[turn]), cp.SHA256) {
				t.Fatal("截斷後未載入成功寫入的版本")
			}
		}
		for _, c := range model.responses[turn].ToolCalls {
			if c.Name == "plan_step_update" {
				c.Arguments["step_id"] = ps[0].CurrentStepID
				c.Arguments["plan_id"] = ps[0].ID
				if turn == 7 {
					c.Arguments["evidence"] = "讀回內容相符"
					c.Arguments["evidence_tool_call_ids"] = []any{"read"}
				}
			}
		}
	}
	runner := newTestRunner(sessions, model, tools)
	runner.Plans = plans
	runner.Context.Capabilities = &fakeCapabilities{}
	runner.ToolCallMode = ToolCallModeNative
	runner.Budget.MaxTurns = 12
	result, err := runner.Run(ctx, Input{Session: session, UserInput: "建立檔案並驗證"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ps, err := plans.List(ctx, session.ID)
	if err != nil || len(ps) != 1 || ps[0].Status != domain.PlanStatusCompleted || len(ps[0].Steps[0].VerifiedEvidence) != 1 || writes != 1 || result.Message.Content != "已讀回檔案。" {
		t.Fatalf("writes=%d result=%v plans=%v err=%v", writes, result.Message.Content, ps, err)
	}
}

func TestExactToolLookupAndBoundedBatch(t *testing.T) {
	catalog := retrievalCatalog(domain.ToolDefinition{Name: "file_edit", Description: "編輯檔案"}, domain.ToolDefinition{Name: "document_edit", Description: "編輯文件"})
	r := newToolRetriever(catalog, "", true)
	result := r.execute(domain.ToolCall{Arguments: map[string]any{"query": "檔案編輯 file_edit 替換文字"}})
	if result.IsError || result.Details["matched"] != 1 || !strings.Contains(result.Content, "file_edit") {
		t.Fatal(result.Content)
	}
	c := domain.ToolCall{Name: "file_edit", Arguments: map[string]any{"new_text": strings.Repeat("棋", 501)}}
	if fileBatchIssue([]domain.ToolCall{c}) != "" || fileBatchIssue([]domain.ToolCall{c, c}) == "" {
		t.Fatal("單筆編輯與檔案批次的派送規則錯誤")
	}
}
