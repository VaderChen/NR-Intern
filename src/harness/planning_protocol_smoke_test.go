package harness

import (
	"context"
	"strings"
	"testing"

	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/tools"
	nativeplans "AgenticService/src/tools/native/plans"
)

func TestSmokeNarrowPlanningCatalogUsesText(t *testing.T) {
	checkPlanningTurn(t, func(r domain.ModelRequest) domain.ModelResponse {
		return domain.ModelResponse{Content: `{"type":"tool_use","tool":"plan_create","input":{"title":"建立遊戲","steps":[{"title":"建立棋盤","verification":"讀回檔案"}]}}`}
	})
}

func checkPlanningTurn(t *testing.T, planResponse func(domain.ModelRequest) domain.ModelResponse) {
	t.Helper()
	ctx := context.Background()
	session := testSession()
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	create := nativeplans.NewCreateTool(plans)
	defs := []domain.ToolDefinition{create.Definition(), nativeplans.NewGetTool(plans).Definition(), nativeplans.NewUpdateStepTool(plans).Definition(), {Name: "directory_list", ReadOnly: true}, {Name: "find_tools", ReadOnly: true}}
	var executed []string
	runtime := &fakeTools{definitions: defs, execute: func(ctx context.Context, s domain.Session, c domain.ToolCall) (domain.ToolExecution, error) {
		executed = append(executed, c.Name)
		if c.Name == "plan_create" {
			return create.Execute(ctx, tools.Invocation{Session: s, Call: c}, nil)
		}
		return domain.ToolExecution{ToolCallID: c.ID, ToolName: c.Name, Content: "已完成查詢"}, nil
	}}
	model := &scriptedModel{responses: []domain.ModelResponse{
		{ToolCalls: []domain.ToolCall{{ID: "list", Name: "directory_list", Arguments: map[string]any{"path": "."}}}},
		{ToolCalls: []domain.ToolCall{{ID: "find", Name: "find_tools", Arguments: map[string]any{"query": "file_edit"}}}},
		{},
	}}
	model.onStream = func(i int) {
		if i != 2 {
			return
		}
		r := model.requests[i]
		if len(r.Tools) != 0 || !strings.Contains(r.ToolPrompt, `"name":"plan_create"`) || strings.Contains(r.ToolPrompt, `"name":"find_tools"`) {
			t.Fatal("規劃請求沒有使用限於計畫的文字目錄")
		}
		results := 0
		for _, m := range r.History {
			if m.Role == "tool" || len(m.ToolCalls) > 0 {
				t.Fatal("規劃回合仍帶原生工具歷史")
			}
			if m.Role == "user" && strings.Contains(m.Content, `"type":"tool_result"`) {
				results++
			}
		}
		if results != 2 {
			t.Fatalf("文字工具結果數量 %d", results)
		}
		model.responses[i] = planResponse(r)
	}
	r := newTestRunner(newMemorySessions(session), model, runtime)
	r.Plans = plans
	r.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{TextPlanningTools: true}}
	r.ToolCallMode = ToolCallModeNative
	r.Budget.MaxTurns = 3
	_, err = r.Run(ctx, Input{Session: session, UserInput: "請幫我建立一個五子棋 HTML，要有演算法對下。"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := plans.List(ctx, session.ID)
	if err != nil || len(stored) != 1 || strings.Join(executed, ",") != "directory_list,find_tools,plan_create" {
		t.Fatalf("計畫數=%d，工具=%v，錯誤=%v", len(stored), executed, err)
	}
}
