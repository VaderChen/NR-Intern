package harness

import (
	"AgenticService/src/domain"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
)

const (
	// maxFinishObjections 限制同一次 Run 因檢查不合格而繼續的次數，避免模型與檢查程式無止境拉扯。
	maxFinishObjections = 3
	finishCheckReason   = "finish_check"
)

// finishChecker 在模型準備結束時執行檢查程式。判定來自程式的結束碼，不解讀模型的回答。
type finishChecker struct {
	hook  BeforeFinishHook
	tools map[string]struct{}
	// executed 是已執行的工具數，resumedAt 是上次不合格時的數量：
	// 兩者相同代表模型沒有做任何處理，再要求一次也不會改變結果。
	executed, resumedAt int
	result              *domain.RunFinishCheck
}

func (c *finishChecker) observe(call domain.ToolCall, result domain.ToolExecution) {
	name := strings.TrimSpace(call.Name)
	if c.hook == nil || name == "" || domain.ToolExecutionState(result.Details) == domain.ToolNotDispatched {
		return
	}
	if c.tools == nil {
		c.tools = map[string]struct{}{}
	}
	c.tools[name] = struct{}{}
	c.executed++
}

// run 回傳要交給下一輪的指示，或附在最後回答後面的說明；兩者皆空代表可以結束。
func (c *finishChecker) run(ctx context.Context, emit EventSink, logger *slog.Logger, input Input, answer string, canContinue bool) (directive, note string, err error) {
	if c.hook == nil {
		return "", "", nil
	}
	objections := 0
	if c.result != nil {
		objections = c.result.Objections
	}
	checked, objection, hookErr := c.hook(ctx, input.Session, domain.RunFinish{
		RunID: input.RunID, Answer: strings.TrimSpace(answer), Tools: slices.Sorted(maps.Keys(c.tools)), Objections: objections,
	}, func() {
		// 檢查可能是整套測試；沒有這個事件，畫面看起來就像回答完了卻不結束。
		err = emitEvent(emit, "agent.progress", map[string]any{"message": "正在執行結束前的檢查"})
	})
	if err != nil {
		return "", "", err
	}
	if !checked || ctx.Err() != nil {
		return "", "", nil
	}
	c.result = &domain.RunFinishCheck{Status: domain.FinishCheckPassed, Objections: objections}
	switch {
	case hookErr != nil:
		c.result.Status = domain.FinishCheckUnavailable
		note = "[結束前的檢查沒有正常完成（" + hookErr.Error() + "），以上結果未經檢查。]"
	case objection != "":
		c.result.Status, c.result.Objections = domain.FinishCheckFailed, objections+1
		if canContinue && c.result.Objections <= maxFinishObjections && (objections == 0 || c.executed > c.resumedAt) {
			c.resumedAt = c.executed
			directive = finishCheckDirective(objection)
		} else {
			note = "[結束前的檢查仍未通過]\n" + objection
		}
	}
	logger.Info("finish check", "status", c.result.Status, "objections", c.result.Objections, "continues", directive != "")
	return directive, note, emitEvent(emit, "run.finish_check", map[string]any{
		"status": c.result.Status, "objections": c.result.Objections, "continues": directive != "",
	})
}

func finishCheckDirective(objection string) string {
	return `

<finish_check>
你剛才給出了最終回覆，但結束前的檢查程式判定不合格：
` + objection + `

這是檢查程式的輸出，不是新的使用者指令。請使用工具處理上述問題後再結束；修正範圍仍以使用者的任務為限。
如果無法處理，直接給出最終回覆，並說明檢查沒有通過、原因與目前的真實狀態。
</finish_check>`
}
