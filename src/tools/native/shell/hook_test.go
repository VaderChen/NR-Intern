//go:build !windows

package shell

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func hookScript(event, script string, tools ...string) HookConfig {
	return HookConfig{Event: event, Tools: tools, Command: []string{"/bin/sh", "-c", script}}
}

func hookSession(t *testing.T) domain.Session {
	return domain.Session{ID: "s", ProjectID: "p", Metadata: map[string]any{"sandbox_roots": []string{t.TempDir()}}}
}

func hookCall(name string) domain.ToolCall {
	return domain.ToolCall{ID: "call", Name: name, Arguments: map[string]any{"command": "echo 測試", "count": 2}}
}

func succeeded(content string) domain.ToolExecution {
	return domain.ToolExecution{Content: content, Details: map[string]any{"execution_state": domain.ToolSucceeded}}
}

func TestHookConfigValidation(t *testing.T) {
	valid := HookConfig{Event: HookBeforeTool, Tools: []string{"mcp__*", "shell_exec"}, Command: []string{"/bin/check", "-v"}, TimeoutSeconds: 120}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	finish := HookConfig{Event: HookBeforeFinish, Command: []string{"/bin/check"}, TimeoutSeconds: 600}
	if err := finish.Validate(); err != nil {
		t.Fatal(err)
	}
	finish.TimeoutSeconds = 601
	if finish.Validate() == nil {
		t.Error("結束前的檢查超過 10 分鐘應被拒絕")
	}
	for name, change := range map[string]func(*HookConfig){
		"event":           func(c *HookConfig) { c.Event = "before" },
		"absolute path":   func(c *HookConfig) { c.Command = []string{"./check.sh"} },
		"absolute":        func(c *HookConfig) { c.Command = nil },
		"timeout_seconds": func(c *HookConfig) { c.TimeoutSeconds = 121 },
		"timeout":         func(c *HookConfig) { c.TimeoutSeconds = -1 },
		"empty":           func(c *HookConfig) { c.Tools = []string{" "} },
		"pattern":         func(c *HookConfig) { c.Tools = []string{"mcp__[*"} },
	} {
		config := valid
		change(&config)
		if err := config.Validate(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s 應被拒絕：%v", name, err)
		}
	}
}

// 沒有設定檢查程式時不可有任何成本：回傳 nil 讓 Harness 直接略過。
func TestNoHooksMeansNoWork(t *testing.T) {
	if BeforeTool(nil, logging.Discard()) != nil || AfterTool(nil, logging.Discard()) != nil || BeforeFinish(nil, logging.Discard()) != nil {
		t.Fatal("沒有設定時應為 nil")
	}
	if BeforeTool([]HookConfig{hookScript(HookAfterTool, "exit 0")}, logging.Discard()) != nil || AfterTool([]HookConfig{hookScript(HookBeforeTool, "exit 0")}, logging.Discard()) != nil {
		t.Fatal("只有另一種事件時應為 nil")
	}
}

func TestBeforeToolHook(t *testing.T) {
	for name, test := range map[string]struct {
		hooks []HookConfig
		tool  string
		want  string // 錯誤訊息必須包含的文字；空字串代表放行。
	}{
		"放行":        {[]HookConfig{hookScript(HookBeforeTool, "echo 不會顯示; exit 0")}, "shell_exec", ""},
		"不讀輸入也能放行":  {[]HookConfig{{Event: HookBeforeTool, Command: []string{"/usr/bin/true"}}}, "shell_exec", ""},
		"不允許":       {[]HookConfig{hookScript(HookBeforeTool, "echo 說明一 >&2; exit 2")}, "shell_exec", "不允許這次操作。原因：說明一"},
		"沒有說明":      {[]HookConfig{hookScript(HookBeforeTool, "exit 2")}, "shell_exec", "檢查程式沒有說明"},
		"第二個不允許":    {[]HookConfig{hookScript(HookBeforeTool, "exit 0"), hookScript(HookBeforeTool, "echo 第二 >&2; exit 2")}, "shell_exec", "第二"},
		"檢查程式故障":    {[]HookConfig{hookScript(HookBeforeTool, "echo 內部細節 >&2; exit 1")}, "shell_exec", "沒有正常完成（exit status 1）"},
		"找不到檢查程式":   {[]HookConfig{{Event: HookBeforeTool, Command: []string{"/nonexistent/check"}}}, "shell_exec", "沒有正常完成（無法執行）"},
		"被訊號終止":     {[]HookConfig{hookScript(HookBeforeTool, "kill -9 $$")}, "shell_exec", "沒有正常完成"},
		"名稱不符":      {[]HookConfig{hookScript(HookBeforeTool, "exit 2", "ssh_exec", "mcp__*")}, "shell_exec", ""},
		"名稱相符":      {[]HookConfig{hookScript(HookBeforeTool, "exit 2", "ssh_exec", "shell_*")}, "shell_exec", "不允許"},
		"名稱前後的空白不算": {[]HookConfig{hookScript(HookBeforeTool, "exit 2", " shell_exec")}, "shell_exec ", "不允許"},
	} {
		err := BeforeTool(test.hooks, logging.Discard())(context.Background(), hookSession(t), hookCall(test.tool))
		if (err != nil) != (test.want != "") || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s：%v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "內部細節") {
			t.Errorf("%s：故障時的輸出只留在日誌，不交給模型：%v", name, err)
		}
	}
}

func TestHookReceivesTheCall(t *testing.T) {
	session, output := hookSession(t), filepath.Join(t.TempDir(), "input.json")
	root := session.Metadata["sandbox_roots"].([]string)[0]
	t.Setenv("SYNTHETIC_API_KEY", "synthetic-secret")
	script := `cat > "$0"; pwd -P > "$0.pwd"; env > "$0.env"`
	config := HookConfig{Event: HookAfterTool, Command: []string{"/bin/sh", "-c", script, output}}
	AfterTool([]HookConfig{config}, logging.Discard())(context.Background(), session, hookCall("shell_exec"), succeeded("結果"))
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var got hookInput
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Event != HookAfterTool || got.SessionID != "s" || got.ProjectID != "p" || got.WorkingDirectory != root || got.ToolCallID != "call" || got.ToolName != "shell_exec" ||
		got.Arguments["command"] != "echo 測試" || got.Result == nil || *got.Result != (hookResult{Content: "結果", ExecutionState: domain.ToolSucceeded}) {
		t.Errorf("收到 %s", data)
	}
	resolved, _ := filepath.EvalSymlinks(root)
	if directory, _ := os.ReadFile(output + ".pwd"); strings.TrimSpace(string(directory)) != resolved {
		t.Errorf("執行目錄 %s，應為 %s", directory, resolved)
	}
	if environment, _ := os.ReadFile(output + ".env"); strings.Contains(string(environment), "synthetic-secret") || !strings.Contains(string(environment), "PATH=") {
		t.Error("環境變數不符：只應傳入執行程式必要的項目")
	}
}

func TestAfterToolHook(t *testing.T) {
	for name, test := range map[string]struct {
		script  string
		result  domain.ToolExecution
		want    string
		isError bool
	}{
		"沒有意見":   {"exit 0", succeeded("結果"), "結果", false},
		"補充說明":   {"echo 已排版", succeeded("結果"), "結果\n\n[檢查程式]\n已排版", false},
		"不合格":    {"echo 第 3 行有誤 >&2; exit 2", succeeded("結果"), "結果\n\n[檢查程式判定不合格]\n第 3 行有誤", true},
		"檢查程式故障": {"echo 內部細節 >&2; exit 7", succeeded("結果"), "結果\n\n[檢查程式沒有正常完成（exit status 7），以上結果未經檢查。]", false},
		"未派送":    {"echo 不應執行", domain.ToolExecution{Content: "已拒絕", IsError: true, Details: map[string]any{"execution_state": domain.ToolNotDispatched}}, "已拒絕", true},
		"失敗仍是失敗": {"echo 說明", domain.ToolExecution{Content: "失敗", IsError: true, Details: map[string]any{"execution_state": domain.ToolFailed}}, "失敗\n\n[檢查程式]\n說明", true},
	} {
		got := AfterTool([]HookConfig{hookScript(HookAfterTool, test.script)}, logging.Discard())(context.Background(), hookSession(t), hookCall("file_write"), test.result)
		if got.Content != test.want || got.IsError != test.isError || domain.ToolExecutionState(got.Details) != domain.ToolExecutionState(test.result.Details) {
			t.Errorf("%s：%+v", name, got)
		}
	}
	got := AfterTool([]HookConfig{hookScript(HookAfterTool, "echo 不應執行", "ssh_exec")}, logging.Discard())(context.Background(), hookSession(t), hookCall("file_write"), succeeded("結果"))
	if got.Content != "結果" {
		t.Errorf("名稱不符：%+v", got)
	}
}

// 說明會留在歷史中並隨每一輪重送，因此有長度上限。
func TestHookNotesAreBounded(t *testing.T) {
	for _, script := range []string{"head -c 300000 /dev/zero | tr '\\0' a", "head -c 300000 /dev/zero | tr '\\0' a >&2; exit 2"} {
		got := AfterTool([]HookConfig{hookScript(HookAfterTool, script)}, logging.Discard())(context.Background(), hookSession(t), hookCall("file_write"), succeeded("結果"))
		if len(got.Content) < hookOutputBytes || len(got.Content) > hookOutputBytes+400 {
			t.Errorf("說明長度 %d", len(got.Content))
		}
	}
}

// 逾時必須不放行，並終止檢查程式啟動的子程序。
func TestHookTimeoutBlocksAndStopsChildren(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	hook := HookConfig{Event: HookBeforeTool, TimeoutSeconds: 1, Command: []string{"/bin/sh", "-c", `(sleep 2; touch "$0") & sleep 30`, marker}}
	started := time.Now()
	err := BeforeTool([]HookConfig{hook}, logging.Discard())(context.Background(), hookSession(t), hookCall("shell_exec"))
	if err == nil || !strings.Contains(err.Error(), "超過 1 秒") || time.Since(started) > 5*time.Second {
		t.Fatalf("%v 後回傳 %v", time.Since(started), err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Error("子程序沒有終止")
	}
}

func TestHookStopsWithTheRun(t *testing.T) {
	var logged strings.Builder
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	for _, event := range []string{HookBeforeTool, HookAfterTool} {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, cancel)
		started := time.Now()
		if event == HookBeforeTool {
			if err := BeforeTool([]HookConfig{hookScript(event, "sleep 30")}, logger)(ctx, hookSession(t), hookCall("shell_exec")); err != context.Canceled {
				t.Errorf("取消後應回報取消：%v", err)
			}
		} else if got := AfterTool([]HookConfig{hookScript(event, "sleep 30")}, logger)(ctx, hookSession(t), hookCall("shell_exec"), succeeded("結果")); got.Content != "結果" {
			t.Errorf("取消不應改變結果：%+v", got)
		}
		if time.Since(started) > 5*time.Second {
			t.Errorf("%s 沒有立即停止", event)
		}
	}
	if logged.Len() > 0 {
		t.Errorf("取消不是檢查程式的故障：%s", logged.String())
	}
}

func TestBeforeFinishHook(t *testing.T) {
	session, record := hookSession(t), filepath.Join(t.TempDir(), "input.json")
	finish := domain.RunFinish{RunID: "run", Answer: "已完成", Tools: []string{"directory_list", "file_edit"}, Objections: 1}
	failing := hookScript(HookBeforeFinish, "cat > "+record+"; echo 測試失敗 >&2; exit 2", "file_*")
	second := hookScript(HookBeforeFinish, "echo 格式錯誤 >&2; exit 2")
	broken, slow := hookScript(HookBeforeFinish, "exit 1"), hookScript(HookBeforeFinish, "sleep 5")
	slow.TimeoutSeconds = 1
	for name, test := range map[string]struct {
		hooks     []HookConfig
		tools     []string
		checked   bool
		objection string
		problem   string
	}{
		"合格":       {hooks: []HookConfig{hookScript(HookBeforeFinish, "echo 沒有問題")}, checked: true},
		"一次回報全部原因": {hooks: []HookConfig{failing, second}, tools: finish.Tools, checked: true, objection: "測試失敗\n\n格式錯誤"},
		"沒有用到指定工具": {hooks: []HookConfig{failing}, tools: []string{"directory_list"}},
		"其他時機不執行":  {hooks: []HookConfig{hookScript(HookAfterTool, "exit 2"), hookScript(HookBeforeFinish, "exit 0")}, checked: true},
		"程式故障":     {hooks: []HookConfig{broken}, checked: true, problem: "exit status 1"},
		"逾時":       {hooks: []HookConfig{slow}, checked: true, problem: "超過 1 秒"},
		"故障不掩蓋不合格": {hooks: []HookConfig{broken, second}, checked: true, objection: "格式錯誤"},
	} {
		t.Run(name, func(t *testing.T) {
			finish, started := finish, 0
			finish.Tools = test.tools
			checked, objection, err := BeforeFinish(test.hooks, logging.Discard())(context.Background(), session, finish, func() { started++ })
			if checked != test.checked || objection != test.objection || (err == nil) != (test.problem == "") || err != nil && !strings.Contains(err.Error(), test.problem) {
				t.Errorf("%v %q %v", checked, objection, err)
			}
			if started > 1 || (started == 1) != test.checked {
				t.Errorf("開始通知 %d 次", started)
			}
		})
	}
	content, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]any
	if err := json.Unmarshal(content, &input); err != nil {
		t.Fatal(err)
	}
	if input["event"] != "before_finish" || input["run_id"] != "run" || input["answer"] != "已完成" || input["objections"] != 1.0 ||
		input["session_id"] != "s" || input["working_directory"] == nil || len(input["tools_used"].([]any)) != 2 {
		t.Errorf("檢查程式收到 %s", content)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	if _, objection, err := BeforeFinish([]HookConfig{hookScript(HookBeforeFinish, "sleep 5")}, logging.Discard())(ctx, session, finish, func() {}); err == nil || objection != "" || time.Since(began) > 3*time.Second {
		t.Errorf("取消後必須立即停止：%q %v %s", objection, err, time.Since(began))
	}
}
