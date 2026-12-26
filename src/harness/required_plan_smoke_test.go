package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/tools"
	files "AgenticService/src/tools/native/files"
	plansnative "AgenticService/src/tools/native/plans"
)

// 重現探索工具同批送出、規劃輪照抄舊工具、修復輪只回覆文字的組合。
// 驗收走真實檔案工具、計畫儲存庫與證據查核。
func TestRequiredPlanSurvivesRepairAndProducesFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply domain.ModelResponse
	}{
		{"只有文字", domain.ModelResponse{Content: "好。"}},
		{"半截工具", domain.ModelResponse{StopReason: "length", ToolCalls: []domain.ToolCall{{ID: "partial", Name: "file_write"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) { smokeRequiredPlan(t, tc.reply) })
	}
}

func smokeRequiredPlan(t *testing.T, repairReply domain.ModelResponse) {
	ctx := context.Background()
	s := testSession()
	root := t.TempDir()
	s.PermissionProfile = "test-write"
	s.Metadata = map[string]any{"workspace_root": root}
	sessions := newMemorySessions(s)
	plans, err := filestore.NewPlanRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tools.NewRegistry(tools.RegistryConfig{
		AllowElevated: true,
		Permissions:   domain.PermissionPolicy{DefaultProfile: s.PermissionProfile, ElevatedProfiles: []string{s.PermissionProfile}},
	}, files.NewDirectoryListTool(4096, 10), files.NewReadTool(4096), files.NewWriteTool(4096), files.NewEditTool(4096), plansnative.NewCreateTool(plans), plansnative.NewUpdateStepTool(plans, sessions), plansnative.NewGetTool(plans))
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	call := func(id, name string, args map[string]any) domain.ModelResponse {
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	step := func(id, status string) domain.ModelResponse {
		return call(id, "plan_step_update", map[string]any{"status": status})
	}
	list := call("list1", "directory_list", map[string]any{"path": "."})
	list.ToolCalls = append(list.ToolCalls, domain.ToolCall{ID: "list2", Name: "directory_list", Arguments: map[string]any{"path": "."}})
	model := &scriptedModel{responses: []domain.ModelResponse{
		list, {Content: `{"type":"tool_use","tool":"directory_list","input":{"path":"."}}`}, repairReply,
		step("s1", "in_progress"), {StopReason: "length"}, {StopReason: "length"}, call("write", "file_write", map[string]any{"path": "index.html", "content": "<html><!--NEXT--></html>"}), step("v1", "verifying"), call("read1", "file_read", map[string]any{"path": "index.html"}), step("unsupported-done1", "completed"), step("done1", "completed"),
		step("s2", "in_progress"), call("edit", "file_edit", map[string]any{"path": "index.html", "old_text": "<!--NEXT-->", "new_text": "<button>開始</button>", "expected_replacements": 1}), step("v2", "verifying"), call("read2", "file_read", map[string]any{"path": "index.html"}), step("done2", "completed"), {Content: "完成"},
	}}
	model.onStream = func(i int) {
		if i == 1 && len(model.requests[i].Tools) != 0 {
			t.Fatal("同批兩次操作後未進規劃輪")
		}
		if i == 2 {
			r := model.requests[i]
			if !strings.Contains(r.PhasePrompt, requiredPlanDirective) {
				t.Fatal("必要規劃仍允許直接收尾")
			}
			for _, m := range r.History {
				if m.Metadata["phase"] == "tool_protocol_repair" {
					t.Fatal("規劃重試仍收到不可用的工具指令")
				}
			}
		}
		if i < 3 || i >= len(model.responses) {
			return
		}
		ps, e := plans.List(ctx, s.ID)
		if e != nil || len(ps) != 1 {
			t.Fatalf("規劃未落盤 err=%v count=%d", e, len(ps))
		}
		for _, c := range model.responses[i].ToolCalls {
			if c.ID == "write" && !strings.Contains(model.requests[i].PhasePrompt, "每段以 250") {
				t.Fatal("連續截斷後未縮小目前步驟的片段上限")
			}
			if c.Name != "plan_step_update" {
				continue
			}
			c.Arguments["step_id"] = ps[0].CurrentStepID
			if c.ID == "unsupported-done1" {
				c.Arguments["evidence"] = "自行宣稱完成"
				continue
			}
			if c.ID == "done1" && currentPlanStep(ps[0]).Status != domain.PlanStepStatusVerifying {
				t.Fatal("缺少工具證據仍完成了步驟")
			}
			if c.Arguments["status"] == "completed" {
				proof := currentPlanStep(ps[0]).LastVerification
				if proof == nil {
					t.Fatal("驗證工具未留下檢查點")
				}
				id := proof.ToolCallID
				c.Arguments["evidence"] = "已讀回檔案並檢查內容"
				c.Arguments["evidence_tool_call_ids"] = []any{id}
			}
		}
	}
	r := newTestRunner(sessions, model, nil)
	r.Tools = reg
	r.Plans = plans
	r.ToolCallMode = ToolCallModeNative
	r.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{TextPlanningTools: true}}
	r.Budget.MaxTurns = 20
	result, err := r.Run(ctx, Input{Session: s, UserInput: "建立 HTML 頁面與按鈕並驗收。"}, func(event domain.EngineEvent) error {
		if event.Type == "tool.execution.end" {
			result := event.Payload["result"].(domain.ToolExecution)
			counts[result.ToolName]++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil || string(data) != "<html><button>開始</button></html>" {
		t.Fatalf("檔案=%q err=%v", data, err)
	}
	ps, err := plans.List(ctx, s.ID)
	if err != nil || len(ps) != 1 || ps[0].Status != domain.PlanStatusCompleted || result.BudgetExceeded != nil || counts["plan_create"] != 1 || counts["file_write"] != 1 || counts["file_edit"] != 1 || counts["directory_list"] != 2 {
		t.Fatalf("結果不完整或工具重複執行 %v", counts)
	}
	for _, st := range ps[0].Steps {
		if !st.RequireToolEvidence || len(st.VerifiedEvidence) != 1 {
			t.Fatal("缺少工具驗收證據")
		}
	}
}

func TestFocusedPlanHistoryPreservesTranscriptAndFailures(t *testing.T) {
	const snapshot = `{"plan":{"id":"p","status":"active","current_step_id":"s","steps":[{"description":"完整步驟"}]}}`
	saved := []domain.Message{
		{Role: "tool", ToolCallID: "ok", ToolName: "plan_create", Content: snapshot},
		{Role: "tool", ToolCallID: "failed", ToolName: "plan_step_update", IsError: true, Content: "查證失敗"},
		{Role: "tool", ToolCallID: "other", ToolName: "plan_create", Content: `{"plan":{"id":"another"}}`},
	}
	history := focusedPlanHistory(saved, "p")
	if len(history) != len(saved) || history[0].ToolCallID != "ok" || strings.Contains(history[0].Content, "完整步驟") || !strings.Contains(history[0].Content, `"current_step_id":"s"`) || saved[0].Content != snapshot {
		t.Fatal("縮短計畫歷史時破壞原始資料或遺失工具識別")
	}
	for i := 1; i < len(saved); i++ {
		if history[i].Content != saved[i].Content {
			t.Fatal("失敗或其他計畫的結果遭覆蓋")
		}
	}
}
