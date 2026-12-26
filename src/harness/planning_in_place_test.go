package harness

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/tools"
	nativeplans "AgenticService/src/tools/native/plans"
)

// runInPlacePlanning 執行兩次查詢後進入規劃的小視窗工作，回傳每次請求與實際執行的工具。
func runInPlacePlanning(t *testing.T, responses ...domain.ModelResponse) ([]domain.ModelRequest, []string, []domain.Plan, error) {
	t.Helper()
	session := testSession()
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	create := nativeplans.NewCreateTool(plans)
	update := nativeplans.NewUpdateStepTool(plans)
	var executed []string
	runtime := &fakeTools{definitions: []domain.ToolDefinition{create.Definition(), nativeplans.NewGetTool(plans).Definition(), update.Definition(), {Name: "directory_list", ReadOnly: true}}, execute: func(ctx context.Context, s domain.Session, c domain.ToolCall) (domain.ToolExecution, error) {
		executed = append(executed, c.Name)
		switch c.Name {
		case "plan_create":
			return create.Execute(ctx, tools.Invocation{Session: s, Call: c}, nil)
		case "plan_step_update":
			return update.Execute(ctx, tools.Invocation{Session: s, Call: c}, nil)
		}
		return domain.ToolExecution{ToolCallID: c.ID, ToolName: c.Name, Content: "已完成查詢"}, nil
	}}
	list := func(id, path string) domain.ModelResponse {
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: "directory_list", Arguments: map[string]any{"path": path}}}}
	}
	model := &scriptedModel{responses: append([]domain.ModelResponse{list("a", "a"), list("b", "b")}, responses...)}
	runner := newTestRunner(newMemorySessions(session), model, runtime)
	runner.Plans = plans
	runner.Context.Capabilities = fixedCapabilities{ReusesPrefix: true, TextPlanningTools: true}
	runner.ToolCallMode = ToolCallModeNative
	runner.Budget.MaxTurns = len(model.responses)
	_, runErr := runner.Run(context.Background(), Input{Session: session, UserInput: "盤點各目錄並整理"}, nil)
	stored, err := plans.List(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	return model.requests, executed, stored, runErr
}

func planCall() domain.ModelResponse {
	return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: "plan", Name: "plan_create", Arguments: map[string]any{
		"title": "盤點", "steps": []any{map[string]any{"title": "列出其餘目錄", "verification": "已取得清單"}}}}}}
}

// samePrefix 比對排在歷史之前的所有內容；任何一項改變，本機伺服器都要重新計算整份提示。
func samePrefix(t *testing.T, name string, left, right domain.ModelRequest) {
	t.Helper()
	if !reflect.DeepEqual(left.Tools, right.Tools) || left.SystemPrompt != right.SystemPrompt || left.HostPrompt != right.HostPrompt ||
		left.ToolPrompt != right.ToolPrompt || left.PhasePrompt != right.PhasePrompt || left.ContextPrompt != right.ContextPrompt {
		t.Fatalf("%s：固定指示或工具目錄改變", name)
	}
}

func lastNote(request domain.ModelRequest) string {
	for index := len(request.History) - 1; index >= 0; index-- {
		if message := request.History[index]; message.Metadata["phase"] == domain.MessagePhaseHarnessNote {
			return message.Content
		}
	}
	return ""
}

// 進入與離開規劃時，提示開頭都不變；規劃指示只附在最後，計畫建立後即註明結束。
func TestPlanningKeepsThePromptPrefix(t *testing.T) {
	requests, executed, stored, _ := runInPlacePlanning(t, planCall(), domain.ModelResponse{Content: "整理完成"})
	if len(requests) < 4 || len(stored) != 1 || strings.Join(executed, ",") != "directory_list,directory_list,plan_create" {
		t.Fatalf("請求 %d，計畫 %d，工具 %v", len(requests), len(stored), executed)
	}
	samePrefix(t, "進入規劃", requests[1], requests[2])
	samePrefix(t, "離開規劃", requests[2], requests[3])
	if len(requests[2].Tools) != 4 || !strings.Contains(lastNote(requests[2]), planningDirective) {
		t.Fatalf("規劃輪的工具 %d 個，註記：%s", len(requests[2].Tools), lastNote(requests[2]))
	}
	if strings.Contains(lastNote(requests[1]), planningDirective) || !strings.Contains(lastNote(requests[3]), "規劃已結束") {
		t.Fatalf("規劃指示的範圍不正確：%s", lastNote(requests[3]))
	}
}

// 目錄仍列出全部工具，但規劃輪只派送計畫工具。模型不照做時，下一輪改用只有計畫工具的請求，
// 規則與原本相同：可以直接回答，不強制建立計畫。
func TestPlanningInPlaceFallsBackToASeparateRequest(t *testing.T) {
	again := domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: "c", Name: "directory_list", Arguments: map[string]any{"path": "c"}}}}
	text := domain.ModelResponse{Content: `{"type":"tool_use","tool":"plan_create","input":{"title":"盤點","steps":[{"title":"列出其餘目錄","verification":"已取得清單"}]}}`}
	requests, executed, stored, _ := runInPlacePlanning(t, again, text, domain.ModelResponse{Content: "整理完成"})
	if len(requests) < 4 || strings.Join(executed, ",") != "directory_list,directory_list,plan_create" || len(stored) != 1 {
		t.Fatalf("請求 %d，計畫 %d，工具 %v", len(requests), len(stored), executed)
	}
	separate := requests[3]
	if len(separate.Tools) != 0 || !strings.Contains(separate.PhasePrompt, "若既有結果已滿足全部需求，直接回覆結果") || strings.Contains(separate.PhasePrompt, requiredPlanDirective) || strings.Contains(separate.ToolPrompt, `"name":"directory_list"`) {
		t.Fatalf("沒有改用專用的規劃請求：工具 %d 個", len(separate.Tools))
	}
	requests, _, stored, err := runInPlacePlanning(t, again, domain.ModelResponse{Content: "兩個目錄都已盤點完成。"})
	if err != nil || len(requests) != 4 || len(stored) != 0 {
		t.Fatalf("不建立計畫而直接回答時應正常完成：請求 %d，計畫 %d，錯誤 %v", len(requests), len(stored), err)
	}
}

// 同一段對話不再嘗試，避免每次規劃都多付一次請求；換了模型則重新判斷。
func TestRejectedPlanningIsRememberedPerModel(t *testing.T) {
	var evidence promptCacheEvidence
	evidence.rejectPlanning("p", "m")
	evidence.observe("p", "m", domain.Usage{CacheReadTokens: 1})
	if !evidence.planningRejected("p", "m") || !evidence.confirmed("p", "m") || evidence.planningRejected("p", "other") {
		t.Fatalf("%+v", evidence)
	}
	evidence.observe("p", "other", domain.Usage{})
	if evidence.planningRejected("p", "m") {
		t.Fatal("換了模型後應清除")
	}
}

func TestPlanningInPlaceMayAnswerDirectly(t *testing.T) {
	requests, _, stored, err := runInPlacePlanning(t, domain.ModelResponse{Content: "兩個目錄都已盤點完成。"})
	if err != nil || len(requests) != 3 || len(stored) != 0 {
		t.Fatalf("請求 %d，計畫 %d，錯誤 %v", len(requests), len(stored), err)
	}
}

// 重新啟動後沿用同一段對話的判斷，不必再試一次。
func TestRejectedPlanningSurvivesRestart(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	(&Runner{Sessions: sessions}).saveConversation(t.Context(), session.ID, runConversation{notes: &runNotes{}, cache: promptCacheEvidence{provider: "p", model: "m", hit: true, ownPlanning: true}}, nil)
	second := &Runner{Sessions: sessions}
	second.recallConversation(t.Context(), session.ID)
	if value, _ := second.conversations.load(session.ID, time.Now()); !value.cache.planningRejected("p", "m") {
		t.Fatalf("%+v", value.cache)
	}
}
