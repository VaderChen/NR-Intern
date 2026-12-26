//go:build !windows

package shell

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

type jobRun struct {
	*testing.T
	ctx       context.Context
	resources *ports.RunResources
	root      string
}

func newJobRun(t *testing.T) *jobRun {
	ctx, resources := ports.WithRunResources(t.Context(), "run_test")
	t.Cleanup(func() { _ = resources.Close() })
	return &jobRun{T: t, ctx: ctx, resources: resources, root: t.TempDir()}
}

func (r *jobRun) call(tool tools.NativeTool, name string, arguments map[string]any) domain.ToolExecution {
	r.Helper()
	result, err := tool.Execute(r.ctx, tools.Invocation{WorkspaceRoot: r.root, Call: domain.ToolCall{ID: "call", Name: name, Arguments: arguments}}, nil)
	if err != nil {
		r.Fatal(err)
	}
	return result
}

func (r *jobRun) start(command string) domain.ToolExecution {
	r.Helper()
	return r.call(New(0, 0), "shell_exec", map[string]any{"command": command, "background": true})
}

func (r *jobRun) job(arguments map[string]any) domain.ToolExecution {
	r.Helper()
	return r.call(NewJobTool(), domain.ShellJobToolName, arguments)
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// childPID 讀取命令寫下的程序編號。
func (r *jobRun) childPID() int {
	r.Helper()
	for range 100 {
		content, _ := os.ReadFile(filepath.Join(r.root, "pid"))
		if pid, err := strconv.Atoi(strings.TrimSpace(string(content))); err == nil {
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.Fatal("命令沒有啟動")
	return 0
}

func (r *jobRun) expectDead(pid int) {
	r.Helper()
	for range 150 {
		if !alive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.Errorf("程序 %d 仍在執行", pid)
}

func TestJobRunsAcrossCallsUntilStopped(t *testing.T) {
	t.Parallel()
	run := newJobRun(t)
	started := run.start(`echo 啟動; echo $$ > pid; i=0; while :; do i=$((i+1)); echo "第 $i 次"; echo 錯誤 >&2; sleep 0.1; done`)
	if started.IsError || started.Details["job_id"] != "job_1" || !strings.Contains(started.Content, "啟動") || domain.ToolExecutionState(started.Details) != domain.ToolSucceeded {
		t.Fatalf("%+v", started)
	}
	pid := run.childPID()
	matched := run.job(map[string]any{"job_id": "job_1", "until_text": "第 8 次"})
	if matched.Details["matched"] != true || !strings.Contains(matched.Content, "執行中") || !strings.Contains(matched.Content, "第 8 次") || !strings.Contains(matched.Content, "錯誤") {
		t.Fatalf("%+v", matched)
	}
	if next := run.job(map[string]any{"job_id": "job_1"}); strings.Contains(next.Content, "第 8 次\n") {
		t.Errorf("已讀取的輸出不應重複：%s", next.Content)
	}
	if missed := run.job(map[string]any{"job_id": "job_1", "until_text": "不會出現", "wait_seconds": 1}); missed.Details["matched"] != false || !strings.Contains(missed.Content, "仍未出現") {
		t.Errorf("%+v", missed)
	}
	if !alive(pid) {
		t.Fatal("背景命令不應在兩次呼叫之間結束")
	}
	if stopped := run.job(map[string]any{"job_id": "job_1", "action": "stop"}); stopped.Details["stopped"] != true || !strings.Contains(stopped.Content, "已停止") {
		t.Errorf("%+v", stopped)
	}
	run.expectDead(pid)
	if again := run.job(map[string]any{"job_id": "job_1", "action": "stop"}); again.IsError {
		t.Errorf("重複停止應照常回報狀態：%+v", again)
	}
}

// Run 結束後不能留下任何背景程序，也不能再啟動新的；忽略結束要求的程式會被強制終止。
func TestJobsEndWithRun(t *testing.T) {
	t.Parallel()
	run := newJobRun(t)
	run.start(`trap '' TERM; echo $$ > pid; while :; do sleep 0.1; done`)
	pid := run.childPID()
	if err := run.resources.Close(); err != nil {
		t.Fatal(err)
	}
	run.expectDead(pid)
	if late := run.start("sleep 5"); !late.IsError || domain.ToolExecutionState(late.Details) != domain.ToolNotDispatched {
		t.Errorf("%+v", late)
	}
	if missing := run.job(map[string]any{"job_id": "job_1"}); !missing.IsError || !strings.Contains(missing.Content, "已隨該次 Run 結束") {
		t.Errorf("%+v", missing)
	}
}

func TestJobOutsideRunIsRefused(t *testing.T) {
	t.Parallel()
	run := &jobRun{T: t, ctx: t.Context(), root: t.TempDir()}
	if result := run.start("echo x > started"); !result.IsError {
		t.Errorf("%+v", result)
	}
	if _, err := os.Stat(filepath.Join(run.root, "started")); err == nil {
		t.Error("不在 Run 之內時不應執行命令")
	}
}

func TestJobReportsEnding(t *testing.T) {
	t.Parallel()
	run := newJobRun(t)
	if failed := run.start("echo 連接埠已被占用 >&2; exit 3"); !failed.IsError || failed.Details["exit_code"] != 3 || !strings.Contains(failed.Content, "連接埠已被占用") || domain.ToolExecutionState(failed.Details) != domain.ToolFailed {
		t.Errorf("立刻失敗的命令應直接回報：%+v", failed)
	}
	run.start("sleep 0.6; echo 完成; exit 4")
	begin := time.Now()
	ended := run.job(map[string]any{"job_id": "job_2", "wait_seconds": 30})
	if ended.IsError || ended.Details["exit_code"] != 4 || !strings.Contains(ended.Content, "exit_code: 4") || !strings.Contains(ended.Content, "完成") {
		t.Errorf("%+v", ended)
	}
	if time.Since(begin) > 5*time.Second {
		t.Error("命令結束後應立即返回")
	}
	run.call(New(0, 0), "shell_exec", map[string]any{"command": "sleep 20", "background": true, "timeout_seconds": 1})
	if timedOut := run.job(map[string]any{"job_id": "job_3", "wait_seconds": 10}); timedOut.Details["timed_out"] != true || !strings.Contains(timedOut.Content, "超過時間上限") {
		t.Errorf("%+v", timedOut)
	}
	if unknown := run.job(map[string]any{"job_id": "job_9"}); !unknown.IsError || !strings.Contains(unknown.Content, "job_1：已結束") {
		t.Errorf("%+v", unknown)
	}
}

func TestJobStartsAreLimitedAndNotDuplicated(t *testing.T) {
	t.Parallel()
	run := newJobRun(t)
	run.start("sleep 20")
	if again := run.start("sleep 20"); again.Details["job_id"] != "job_1" || !strings.Contains(again.Content, "沒有重複啟動") {
		t.Errorf("%+v", again)
	}
	run.job(map[string]any{"job_id": "job_1", "action": "stop"})
	if restarted := run.start("sleep 20"); restarted.Details["job_id"] != "job_2" {
		t.Errorf("停止後應可用相同命令重新啟動：%+v", restarted)
	}
	for index := range maxRunningJobs - 1 {
		run.start(fmt.Sprintf("sleep 3%d", index))
	}
	if extra := run.start("sleep 99"); !extra.IsError || !strings.Contains(extra.Content, "最多") {
		t.Errorf("%+v", extra)
	}
}

// 就緒訊息常在啟動的當下就出現；之後等待同一段文字應立即返回，再等一次才是等新的輸出。
func TestJobFindsTextShownAtStart(t *testing.T) {
	t.Parallel()
	run := newJobRun(t)
	if started := run.start("echo ready; sleep 20"); !strings.Contains(started.Content, "ready") {
		t.Fatalf("%+v", started)
	}
	begin := time.Now()
	if found := run.job(map[string]any{"job_id": "job_1", "until_text": "ready"}); found.Details["matched"] != true || time.Since(begin) > 5*time.Second {
		t.Errorf("%v %+v", time.Since(begin), found)
	}
	if again := run.job(map[string]any{"job_id": "job_1", "until_text": "ready", "wait_seconds": 1}); again.Details["matched"] != false {
		t.Errorf("%+v", again)
	}
}

func TestJobWaitStopsWithRun(t *testing.T) {
	t.Parallel()
	run := newJobRun(t)
	run.start("sleep 20")
	ctx, cancel := context.WithCancel(run.ctx)
	time.AfterFunc(100*time.Millisecond, cancel)
	begin := time.Now()
	_, err := NewJobTool().Execute(ctx, tools.Invocation{Call: domain.ToolCall{Arguments: map[string]any{"job_id": "job_1", "wait_seconds": 60}}}, nil)
	if err == nil || time.Since(begin) > 5*time.Second {
		t.Errorf("取消時應立即返回：%v", err)
	}
}

// 一般命令留下的背景程式會被終止；必須說明，否則模型會以為伺服器仍在執行。
func TestShellReportsTerminatedBackgroundProcess(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"sleep 30 & echo $! > pid; echo ok", "nohup sleep 30 >/dev/null 2>&1 & echo $! > pid; echo ok"} {
		run := newJobRun(t)
		result := run.call(New(0, 0), "shell_exec", map[string]any{"command": command})
		if result.IsError || result.Details["exit_code"] != 0 || result.Details["background_terminated"] != true || !strings.Contains(result.Content, "background=true") || domain.ToolExecutionState(result.Details) != domain.ToolSucceeded {
			t.Errorf("%s：%+v", command, result)
		}
		run.expectDead(run.childPID())
	}
	run := newJobRun(t)
	if result := run.call(New(0, 0), "shell_exec", map[string]any{"command": "echo a | cat; (echo b; exit 0)"}); result.Details["background_terminated"] != nil {
		t.Errorf("%+v", result)
	}
}

func TestJobOutputKeepsRecentText(t *testing.T) {
	t.Parallel()
	output := &jobOutput{}
	line := strings.Repeat("產線狀態", 50) + "\n"
	written := 0
	for written < 5*maxJobOutput {
		count, _ := output.Write([]byte(line))
		written += count
	}
	if cap(output.data) > 3*maxJobOutput {
		t.Errorf("保留 %d bytes", cap(output.data))
	}
	text := output.take(false)
	if !utf8.ValidString(text) || !strings.HasPrefix(text, "[省略較早的 ") || !strings.HasSuffix(text, line) || len(text) > maxJobOutput+100 {
		t.Errorf("長度 %d，開頭 %q", len(text), text[:60])
	}
	// 一個字分成兩次寫入：先保留，完整後才交出。
	word := []byte("完成")
	_, _ = output.Write(word[:4])
	if got := output.take(false); got != "完" {
		t.Errorf("%q", got)
	}
	_, _ = output.Write(word[4:])
	if got := output.take(false); got != "成" {
		t.Errorf("%q", got)
	}
	// 要等待的文字可能跨過兩次寫入，但不包含已讀取的內容。
	_, _ = output.Write([]byte("listen"))
	if output.contains("listening") {
		t.Error("尚未完整")
	}
	_, _ = output.Write([]byte("ing"))
	if !output.contains("listening") {
		t.Error("跨過兩次寫入的文字沒有找到")
	}
	output.take(false)
	if !output.contains("listening") {
		t.Error("啟動時顯示過、但 shell_job 尚未回報的內容仍應符合")
	}
	output.markSeen()
	if output.contains("listening") {
		t.Error("已回報的內容不應再次符合")
	}
}
