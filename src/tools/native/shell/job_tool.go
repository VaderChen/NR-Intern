package shell

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/internal/toolutil"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const (
	maxJobWait = 10 * time.Minute
	// defaultUntilWait 是只指定 until_text 時的等待時間。
	defaultUntilWait = 30 * time.Second
)

// startJob 啟動背景命令。先觀察一小段時間，立刻失敗的命令直接回報結果。
func (t *Tool) startJob(ctx context.Context, invocation tools.Invocation, workingDirectory string) (domain.ToolExecution, error) {
	call := invocation.Call
	if err := ctx.Err(); err != nil {
		return domain.ToolExecution{}, err
	}
	running := runJobs(ctx)
	if running == nil {
		return shellFailure(call, "目前無法啟動背景命令，請改用一般執行方式", nil), nil
	}
	maximum := int(t.MaxTimeout.Seconds())
	timeout := time.Duration(toolutil.Int(call.Arguments, "timeout_seconds", maximum, 1, maximum)) * time.Second
	started, existing, err := running.start(jobSignature(call.Arguments, workingDirectory), timeout, func(output io.Writer) (*exec.Cmd, processGroup, error) {
		adapter := currentPlatformAdapter()
		command, _, err := prepareCommand(adapter, call.Arguments, workingDirectory)
		if err != nil {
			return nil, nil, err
		}
		command.Stdout, command.Stderr = output, output
		if err := command.Start(); err != nil {
			return nil, nil, err
		}
		group, err := adapter.Attach(command)
		if err != nil {
			_ = command.Process.Kill()
			if group != nil {
				_ = group.Close()
			}
			go func() { _ = command.Wait() }()
			return nil, nil, errors.New("無法建立程序樹管理，已中止命令：" + err.Error())
		}
		return command, group, nil
	})
	if err != nil {
		return shellFailure(call, err.Error(), nil), nil
	}
	if existing {
		return jobResult(call, started, started.report("相同的命令已在背景執行，沒有重複啟動。")), nil
	}
	if _, err := started.await(ctx, "", startGrace); err != nil {
		return domain.ToolExecution{}, err
	}
	note := "已在背景啟動。用 " + domain.ShellJobToolName + " 讀取輸出、等待或停止；本次工作結束時會一併終止。"
	if started.finished() {
		note = "命令已經結束，沒有在背景執行。"
	}
	result := jobResult(call, started, started.report(note))
	if exitCode, ended := result.Details["exit_code"].(int); ended && exitCode != 0 {
		result.IsError = true
		result.Details["execution_state"] = domain.ToolFailed
	}
	return result, nil
}

func jobResult(call domain.ToolCall, item *job, content string) domain.ToolExecution {
	details := item.details()
	details["execution_state"] = domain.ToolSucceeded
	return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: content, Details: details}
}

func jobReport(call domain.ToolCall, item *job, note string) domain.ToolExecution {
	result := jobResult(call, item, item.report(note))
	item.output.markSeen()
	return result
}

// JobTool 讀取、等待或停止這次 Run 啟動的背景命令。
type JobTool struct{}

func NewJobTool() *JobTool { return &JobTool{} }

func (t *JobTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:         domain.ShellJobToolName,
		Label:        "查看背景命令",
		Version:      "1.0.0",
		Category:     "system",
		Description:  "查看或停止 shell_exec 的背景命令，回傳狀態與新輸出。",
		Platforms:    []string{"darwin", "linux", "windows"},
		Capabilities: []string{"shell", "background-job", "bounded-output"},
		// 只能操作已核准啟動的命令，不需要再次核准；沒有 Shell 權限的對話則看不到。
		ReadOnly:           true,
		RequiresPermission: true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":       map[string]any{"type": "string"},
				"action":       map[string]any{"type": "string", "enum": []string{"read", "stop"}},
				"wait_seconds": map[string]any{"type": "integer", "minimum": 0, "maximum": int(maxJobWait.Seconds()), "description": "最多等待秒數；命令結束或出現 until_text 時提早返回"},
				"until_text":   map[string]any{"type": "string", "description": "要等待的輸出，例如伺服器就緒的訊息"},
			},
			"required": []string{"job_id"},
		},
	}
}

func (t *JobTool) Execute(ctx context.Context, invocation tools.Invocation, sink ports.ToolUpdateSink) (domain.ToolExecution, error) {
	call := invocation.Call
	running := runJobs(ctx)
	id := toolutil.String(call.Arguments, "job_id")
	var item *job
	if running != nil {
		item = running.find(id)
	}
	if item == nil {
		return shellFailure(call, fmt.Sprintf("找不到背景命令 %q。%s", id, running.describe()), nil), nil
	}
	switch action := strings.ToLower(toolutil.String(call.Arguments, "action")); action {
	case "", "read":
	case "stop":
		item.stop(jobStopped)
		return jobReport(call, item, ""), nil
	default:
		return shellFailure(call, fmt.Sprintf("action %q 不支援，請使用 read 或 stop", action), nil), nil
	}
	// 保留 until_text 的前後空白：它可能是要比對的內容。
	until, _ := call.Arguments["until_text"].(string)
	fallback := 0
	if until != "" {
		fallback = int(defaultUntilWait.Seconds())
	}
	seconds := toolutil.Int(call.Arguments, "wait_seconds", fallback, 0, int(maxJobWait.Seconds()))
	if seconds > 0 && sink != nil && !item.finished() {
		_ = sink(domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Details: map[string]any{"phase": "waiting", "job_id": item.id, "duration_seconds": seconds}})
	}
	found, err := item.await(ctx, until, time.Duration(seconds)*time.Second)
	if err != nil {
		return domain.ToolExecution{}, err
	}
	note := ""
	switch {
	case until == "":
	case found:
		note = fmt.Sprintf("已出現 %q。", until)
	case item.finished():
		note = fmt.Sprintf("命令結束前沒有出現 %q。", until)
	default:
		note = fmt.Sprintf("等待 %d 秒後仍未出現 %q。", seconds, until)
	}
	result := jobReport(call, item, note)
	if until != "" {
		result.Details["matched"] = found
	}
	return result, nil
}
