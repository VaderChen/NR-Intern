package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/valueutil"
	"context"
	"errors"
	"time"
)

// 整批已執行的結果優先保存；事件通道或其中一筆失敗，不能丟掉其他工具的真實觀察。
// 並行群組最多 8 筆，未派送收尾可有更多筆；皆共用有界 context，不因每筆失敗重設逾時。
func (r *Runner) persistToolOutcomes(ctx context.Context, sessionID, operationID, turnID string, outcomes []toolOutcome, readOnly map[string]bool) ([]domain.Message, error) {
	persistCtx, cancel := persistContext(ctx)
	defer cancel()
	messages := make([]domain.Message, len(outcomes))
	entries := make([]domain.SessionEntry, 0, 2*len(outcomes))
	var failures []error
	for i, outcome := range outcomes {
		if outcome.err != nil {
			failures = append(failures, outcome.err)
		}
		call, result := outcome.call, outcome.result
		message := domain.Message{
			ID: domain.NewID("msg"), SessionID: sessionID, Role: "tool",
			Content: result.Content, ToolCallID: call.ID, ToolName: call.Name, IsError: result.IsError,
			Metadata: valueutil.CloneMap(result.Details), CreatedAt: time.Now().UTC(), Images: outcome.images,
		}
		if message.Metadata == nil {
			message.Metadata = map[string]any{}
		}
		message.Metadata["internal"] = true
		message.Metadata["phase"] = "tool_observation"
		message.Metadata["tool_read_only"] = readOnly[call.Name]
		message.Metadata["tool_contract_id"] = call.ExpectedContractID
		messages[i] = message
		// 內容與 details 只存在同一批寫入的訊息裡。這筆紀錄曾各存一份，長對話的紀錄因此多出三成以上。
		entries = append(entries, messageEntry(sessionID, message), recordEntry(sessionID, domain.SessionEntryToolFinished, map[string]any{
			"operation_id": operationID, "turn_id": turnID, "tool_call_id": call.ID,
			"tool_name": call.Name, "status": toolExecutionStatus(result), "is_error": result.IsError,
			"duration_ms": outcome.duration.Milliseconds(), "message_id": message.ID, "result_bytes": len(result.Content),
		}))
	}
	if err := appendEntries(persistCtx, r.Sessions, sessionID, entries, 2); err != nil {
		failures = append(failures, err)
	}
	return messages, errors.Join(failures...)
}

func toolMessageHeader(message domain.Message) domain.Message {
	return domain.Message{
		ID: message.ID, SessionID: message.SessionID, Role: message.Role,
		ToolCallID: message.ToolCallID, ToolName: message.ToolName, IsError: message.IsError,
		Metadata: map[string]any{"internal": true, "phase": "tool_observation"}, CreatedAt: message.CreatedAt,
	}
}

// 僅供尚未進入執行群組的呼叫使用。整批先保存，再由呼叫端輸出事件；
// 一律共用有界 context，事件中斷不能讓後半批次消失。
func (r *Runner) persistUndispatched(ctx context.Context, sessionID, operationID, turnID string, calls []domain.ToolCall, content, budgetResource string) ([]domain.Message, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	outcomes := make([]toolOutcome, len(calls))
	for i, call := range calls {
		details := map[string]any{"synthesized": true, "execution_state": domain.ToolNotDispatched, "operation_id": operationID}
		if budgetResource != "" {
			details["budget_exceeded"] = budgetResource
		}
		outcomes[i] = toolOutcome{call: call, result: domain.ToolExecution{
			ToolCallID: call.ID, ToolName: call.Name, IsError: true, Content: content, Details: details,
		}}
	}
	return r.persistToolOutcomes(ctx, sessionID, operationID, turnID, outcomes, nil)
}
