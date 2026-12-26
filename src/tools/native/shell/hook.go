package shell

import (
	"AgenticService/src/domain"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/internal/toolutil"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// 檢查程式由管理者寫在伺服器的設定檔，在工具執行前後，以及模型準備結束時執行。它以伺服器的身分執行命令，
// 因此沒有對應的 HTTP 設定，也不從專案目錄讀取：能改專案檔案的人不應取得執行命令的能力。
const (
	HookBeforeTool = "before_tool"
	HookAfterTool  = "after_tool"
	// HookBeforeFinish 在模型準備結束時執行，例如跑完測試才算完成。
	HookBeforeFinish = "before_finish"

	// hookObjects 是檢查程式表示「不允許」或「不合格」的結束碼。其他非零結束碼視為檢查程式本身故障。
	hookObjects        = 2
	defaultHookTimeout = 10 * time.Second
	maxHookTimeout     = 2 * time.Minute
	// 結束前的檢查通常是建置或測試，需要比單一工具更久的時間。
	maxFinishHookTimeout = 10 * time.Minute
	// hookOutputBytes 限制交給模型的說明長度；內容會留在歷史中，之後每一輪都要重送。
	hookOutputBytes = 4 * 1024
)

// HookConfig 是設定檔 tool_hooks 的一個項目。
type HookConfig struct {
	Event string `json:"event"`
	// Tools 是適用的工具名稱，可使用 * 與 ?；留空代表全部工具。
	// before_finish 則是這次 Run 執行過其中任一工具才檢查，留空代表每次都檢查。
	Tools []string `json:"tools,omitempty"`
	// Command 是程式的絕對路徑與參數，不經過 shell 解析。
	Command        []string `json:"command"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

func (c HookConfig) Validate() error {
	limit := maxHookTimeout
	switch c.Event {
	case HookBeforeTool, HookAfterTool:
	case HookBeforeFinish:
		limit = maxFinishHookTimeout
	default:
		return fmt.Errorf("event must be %s, %s or %s", HookBeforeTool, HookAfterTool, HookBeforeFinish)
	}
	// 相對路徑會依當時的工作目錄找到不同的程式。
	if len(c.Command) == 0 || !filepath.IsAbs(c.Command[0]) {
		return errors.New("command must start with an absolute path")
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > int(limit/time.Second) {
		return fmt.Errorf("timeout_seconds must be between 0 and %d", int(limit/time.Second))
	}
	for _, pattern := range c.Tools {
		if strings.TrimSpace(pattern) == "" {
			return errors.New("tools must not contain empty names")
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("tools pattern %q: %w", pattern, err)
		}
	}
	return nil
}

func (c HookConfig) matches(tool string) bool {
	return len(c.Tools) == 0 || slices.ContainsFunc(c.Tools, func(pattern string) bool {
		matched, err := path.Match(strings.TrimSpace(pattern), strings.TrimSpace(tool))
		return err == nil && matched
	})
}

func (c HookConfig) timeout() time.Duration {
	if c.TimeoutSeconds <= 0 {
		return defaultHookTimeout
	}
	return time.Duration(c.TimeoutSeconds) * time.Second
}

// hookInput 由標準輸入交給檢查程式；參數可能含有敏感內容，不放在命令列或環境變數。
type hookInput struct {
	Event            string         `json:"event"`
	SessionID        string         `json:"session_id"`
	ProjectID        string         `json:"project_id,omitempty"`
	WorkingDirectory string         `json:"working_directory,omitempty"`
	ToolCallID       string         `json:"tool_call_id"`
	ToolName         string         `json:"tool_name"`
	Arguments        map[string]any `json:"arguments"`
	Result           *hookResult    `json:"result,omitempty"`
}

// finishHookInput 是結束前的檢查收到的內容。
type finishHookInput struct {
	Event            string   `json:"event"`
	SessionID        string   `json:"session_id"`
	ProjectID        string   `json:"project_id,omitempty"`
	WorkingDirectory string   `json:"working_directory,omitempty"`
	RunID            string   `json:"run_id,omitempty"`
	Answer           string   `json:"answer"`
	ToolsUsed        []string `json:"tools_used"`
	Objections       int      `json:"objections"`
}

type hookResult struct {
	Content        string `json:"content"`
	IsError        bool   `json:"is_error"`
	ExecutionState string `json:"execution_state"`
}

// BeforeTool 回傳工具執行前的檢查；沒有設定時為 nil。檢查沒有正常完成時一律不放行。
func BeforeTool(configs []HookConfig, logger *slog.Logger) func(context.Context, domain.Session, domain.ToolCall) error {
	hooks := hooksFor(configs, HookBeforeTool)
	if len(hooks) == 0 {
		return nil
	}
	return func(ctx context.Context, session domain.Session, call domain.ToolCall) error {
		for _, hook := range hooks {
			if !hook.matches(call.Name) {
				continue
			}
			objection, _, err := runHook(ctx, hook, session, call, nil)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				logHookFailure(logger, hook, session, call, err)
				return fmt.Errorf("工具未執行：檢查程式沒有正常完成（%s）。這是設定問題，重試不會改變結果；請告知使用者。", hookProblem(err, hook))
			}
			if objection != "" {
				return fmt.Errorf("工具未執行：檢查程式不允許這次操作。原因：%s", objection)
			}
		}
		return nil
	}
}

// AfterTool 回傳工具執行後的檢查；沒有設定時為 nil。它只能補充說明或把結果判為不合格，不能取代工具的結果。
func AfterTool(configs []HookConfig, logger *slog.Logger) func(context.Context, domain.Session, domain.ToolCall, domain.ToolExecution) domain.ToolExecution {
	hooks := hooksFor(configs, HookAfterTool)
	if len(hooks) == 0 {
		return nil
	}
	return func(ctx context.Context, session domain.Session, call domain.ToolCall, result domain.ToolExecution) domain.ToolExecution {
		state := domain.ToolExecutionState(result.Details)
		if state == domain.ToolNotDispatched {
			return result
		}
		observed := &hookResult{Content: result.Content, IsError: result.IsError, ExecutionState: state}
		for _, hook := range hooks {
			if !hook.matches(call.Name) {
				continue
			}
			objection, note, err := runHook(ctx, hook, session, call, observed)
			switch {
			case ctx.Err() != nil:
				return result
			case err != nil:
				logHookFailure(logger, hook, session, call, err)
				result.Content += fmt.Sprintf("\n\n[檢查程式沒有正常完成（%s），以上結果未經檢查。]", hookProblem(err, hook))
			case objection != "":
				result.IsError = true
				result.Content += "\n\n[檢查程式判定不合格]\n" + objection
			case note != "":
				result.Content += "\n\n[檢查程式]\n" + note
			}
		}
		return result
	}
}

// BeforeFinish 回傳模型準備結束時的檢查；沒有設定時為 nil。多個程式的不合格原因會一起回報，
// 讓模型一次處理。err 是檢查沒有正常完成的原因，只在沒有其他不合格原因時回傳。
func BeforeFinish(configs []HookConfig, logger *slog.Logger) func(context.Context, domain.Session, domain.RunFinish, func()) (bool, string, error) {
	hooks := hooksFor(configs, HookBeforeFinish)
	if len(hooks) == 0 {
		return nil
	}
	return func(ctx context.Context, session domain.Session, finish domain.RunFinish, started func()) (checked bool, objection string, err error) {
		var objections []string
		for _, hook := range hooks {
			if len(hook.Tools) > 0 && !slices.ContainsFunc(finish.Tools, hook.matches) {
				continue
			}
			if !checked {
				checked = true
				started()
			}
			reason, _, runErr := runHookProgram(ctx, hook, session, func(directory string) any {
				return finishHookInput{
					Event: hook.Event, SessionID: session.ID, ProjectID: session.ProjectID, WorkingDirectory: directory,
					RunID: finish.RunID, Answer: finish.Answer, ToolsUsed: append([]string{}, finish.Tools...), Objections: finish.Objections,
				}
			})
			if ctx.Err() != nil {
				return true, "", ctx.Err()
			}
			if runErr != nil {
				logger.Warn("finish hook failed", "command", hook.Command[0], "session_id", session.ID, "error", runErr)
				err = errors.New(hookProblem(runErr, hook))
			} else if reason != "" {
				objections = append(objections, reason)
			}
		}
		if len(objections) > 0 {
			return true, strings.Join(objections, "\n\n"), nil
		}
		return checked, "", err
	}
}

func hooksFor(configs []HookConfig, event string) []HookConfig {
	return slices.DeleteFunc(slices.Clone(configs), func(config HookConfig) bool { return config.Event != event })
}

func runHook(ctx context.Context, hook HookConfig, session domain.Session, call domain.ToolCall, result *hookResult) (objection, note string, err error) {
	return runHookProgram(ctx, hook, session, func(directory string) any {
		return hookInput{
			Event: hook.Event, SessionID: session.ID, ProjectID: session.ProjectID, WorkingDirectory: directory,
			ToolCallID: call.ID, ToolName: call.Name, Arguments: call.Arguments, Result: result,
		}
	})
}

// runHookProgram 執行一個檢查程式。objection 是不允許或不合格的原因，note 是正常結束時的標準輸出；
// 逾時、無法啟動與其他結束碼都以 err 回報。input 收到對話的預設資料夾，沒有時為空字串。
func runHookProgram(ctx context.Context, hook HookConfig, session domain.Session, input func(directory string) any) (objection, note string, err error) {
	directory, workspace := os.TempDir(), ""
	if roots := tools.SessionRoots(session); len(roots) > 0 {
		directory, workspace = roots[0], roots[0]
	}
	payload, err := json.Marshal(input(workspace))
	if err != nil {
		return "", "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, hook.timeout())
	defer cancel()
	adapter := currentPlatformAdapter()
	command := exec.Command(hook.Command[0], hook.Command[1:]...)
	command.Dir = directory
	command.Env = safeEnvironment(os.Environ())
	command.Stdin = bytes.NewReader(payload)
	command.WaitDelay = 2 * time.Second
	stdout, stderr := toolutil.NewLimitedBuffer(hookOutputBytes), toolutil.NewLimitedBuffer(hookOutputBytes)
	command.Stdout, command.Stderr = stdout, stderr
	adapter.Prepare(command)
	if err := command.Start(); err != nil {
		return "", "", err
	}
	group, err := adapter.Attach(command)
	if group != nil {
		defer group.Close()
	}
	if err != nil {
		_ = command.Process.Kill()
		go func() { _ = command.Wait() }()
		return "", "", err
	}
	// 讀完標準輸入之前就結束，或留下仍持有輸出的子程序，都不影響已經確定的結束碼。
	runErr, _, completed := waitForCommand(runCtx, command, group)
	if err := runCtx.Err(); err != nil && errors.Is(runErr, err) {
		return "", "", err
	}
	if !completed || command.ProcessState == nil {
		return "", "", runErr
	}
	switch command.ProcessState.ExitCode() {
	case 0:
		return "", strings.TrimSpace(stdout.String()), nil
	case hookObjects:
		if objection = strings.TrimSpace(stderr.String()); objection == "" {
			objection = "檢查程式沒有說明。"
		}
		return objection, "", nil
	}
	return "", "", &hookExitError{state: command.ProcessState.String(), stderr: strings.TrimSpace(stderr.String())}
}

type hookExitError struct{ state, stderr string }

func (e *hookExitError) Error() string { return strings.TrimSpace(e.state + " " + e.stderr) }

// hookProblem 是可以交給模型的原因，不含檢查程式的輸出與路徑。
func hookProblem(err error, hook HookConfig) string {
	var exit *hookExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("超過 %d 秒", int(hook.timeout()/time.Second))
	case errors.As(err, &exit):
		return exit.state
	}
	return "無法執行"
}

func logHookFailure(logger *slog.Logger, hook HookConfig, session domain.Session, call domain.ToolCall, err error) {
	logger.Warn("tool hook failed", "event", hook.Event, "command", hook.Command[0], "tool_name", call.Name, "session_id", session.ID, "error", err)
}
