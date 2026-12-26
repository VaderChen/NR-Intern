package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"AgenticService/src/internal/valueutil"
	"AgenticService/src/memory"
	"AgenticService/src/ports"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// 本檔收納從 Runner.Run 抽出的區段。每個函式只負責一段原本內嵌在 Run 的
// 記錄與事件發送，事件順序與 payload 必須與抽出前完全一致。

// turnReference 是回合收尾與稽核記錄共用的識別資料。
type turnReference struct {
	sessionID   string
	operationID string
	id          string
	number      int
	startedAt   time.Time
}

// operationFinish 是 Run 離開時收尾所需的狀態快照。
type operationFinish struct {
	input          Input
	operationID    string
	providerID     string
	modelID        string
	startedAt      time.Time
	budget         *runBudgetTracker
	turn           *turnLifecycle
	logger         *slog.Logger
	finalMessageID string
	pendingTurnID  string
	undispatched   []domain.ToolCall
}

// finishOperation 是 Run 所有退出路徑共用的收尾：補寫未派送的工具結果、彙總
// 用量、補齊未結束的回合，再保存 operation_finished 並發送 agent.end。
// recover 必須留在 Run 的 defer 內，這裡只處理 recover 之後的部分。
func (r *Runner) finishOperation(ctx context.Context, state operationFinish, emit EventSink, output *domain.RunResult, runErr error) error {
	sessionID := state.input.Session.ID
	if len(state.undispatched) > 0 {
		_, persistErr := r.persistUndispatched(ctx, sessionID, state.operationID, state.pendingTurnID, state.undispatched, "工具未執行：Run 已在派送前停止。", "")
		runErr = errors.Join(runErr, persistErr)
	}
	usage := state.budget.usageSnapshot()
	output.Usage = &domain.RunUsage{
		ProviderID:      state.providerID,
		Model:           state.modelID,
		InputTokens:     usage.InputTokens,
		OutputTokens:    usage.OutputTokens,
		TotalTokens:     usage.Total(),
		CacheReadTokens: usage.CacheReadTokens, CacheWriteTokens: usage.CacheWriteTokens, WebSearches: usage.WebSearches,
		ByModel: state.budget.modelUsage(),
	}
	status := operationStatus(ctx, runErr)
	recordContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if turn := state.turn; turn.id != "" && !turn.finished {
		turnErr := r.finishTurn(recordContext, sessionID, state.operationID, turn.id, turn.number, turn.startedAt, status, turn.toolCount, turn.response, runErr)
		runErr = errors.Join(runErr, turnErr)
		status = operationStatus(ctx, runErr)
	}
	data := map[string]any{
		"operation_id":     state.operationID,
		"run_id":           strings.TrimSpace(state.input.RunID),
		"status":           status,
		"final_message_id": state.finalMessageID,
		"duration_ms":      time.Since(state.startedAt).Milliseconds(),
	}
	if runErr != nil {
		data["error"] = runErr.Error()
		// 重新開啟對話時只讀得到這筆紀錄，錯誤碼要一起留下才能顯示處理方式。
		if kind := domain.ClassifyProviderFailure(runErr); kind != "" {
			data["error_code"] = kind
		}
	}
	if _, recordErr := appendRecord(recordContext, r.Sessions, sessionID, domain.SessionEntryOperationFinished, data); recordErr != nil {
		runErr = errors.Join(runErr, recordErr)
		status = operationStatus(ctx, runErr)
	}
	endPayload := map[string]any{
		"outcome": status, "operation_id": state.operationID, "final_message_id": state.finalMessageID,
	}
	if runErr != nil {
		endPayload["error"] = runErr.Error()
	}
	if emitErr := emitEvent(emit, "agent.end", endPayload); emitErr != nil {
		runErr = errors.Join(runErr, emitErr)
		status = operationStatus(ctx, runErr)
		data["status"], data["error"] = status, runErr.Error()
		_, recordErr := appendRecord(recordContext, r.Sessions, sessionID, domain.SessionEntryOperationFinished, data)
		runErr = errors.Join(runErr, recordErr)
	}
	if runErr != nil {
		state.logger.Error("harness run finished", "outcome", status, "duration_ms", time.Since(state.startedAt).Milliseconds(), "error", runErr)
	} else {
		state.logger.Info("harness run finished", "outcome", status, "duration_ms", time.Since(state.startedAt).Milliseconds())
	}
	return runErr
}

// recordUserMessage 把這一輪的使用者訊息寫入 transcript 並發送訊息生命週期事件。
func (r *Runner) recordUserMessage(ctx context.Context, input Input, emit EventSink) (domain.Message, error) {
	userMessage := domain.Message{
		ID:        domain.NewID("msg"),
		SessionID: input.Session.ID,
		Role:      "user",
		Content:   strings.TrimSpace(input.UserInput),
		Metadata:  valueutil.CloneMap(input.Metadata),
		CreatedAt: time.Now().UTC(),
		Images:    r.attachedImages(ctx, input, logging.Or(r.Logger)),
	}
	if _, err := appendMessage(ctx, r.Sessions, input.Session.ID, userMessage); err != nil {
		return domain.Message{}, err
	}
	if err := emitMessageLifecycle(emit, "message.start", userMessage); err != nil {
		return domain.Message{}, err
	}
	if err := emitMessageLifecycle(emit, "message.end", userMessage); err != nil {
		return domain.Message{}, err
	}
	return userMessage, nil
}

// injectRunInputs 取出 Run 執行中追加的使用者訊息，依送達順序寫入 transcript，
// 並發送與一般使用者訊息相同的生命週期事件。回傳已寫入的訊息。
func (r *Runner) injectRunInputs(ctx context.Context, input Input, emit EventSink, turn int) ([]domain.RunInputMessage, error) {
	queued := input.Inputs.Take()
	if len(queued) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(queued))
	for _, item := range queued {
		metadata := map[string]any{"inserted": true, "input_id": item.ID}
		if item.ClientID != "" {
			metadata["client_id"] = item.ClientID
		}
		message := domain.Message{
			ID:        domain.NewID("msg"),
			SessionID: input.Session.ID,
			Role:      "user",
			Content:   strings.TrimSpace(item.Content),
			Metadata:  metadata,
			CreatedAt: time.Now().UTC(),
		}
		if _, err := appendMessage(ctx, r.Sessions, input.Session.ID, message); err != nil {
			return nil, err
		}
		if err := emitMessageLifecycle(emit, "message.start", message); err != nil {
			return nil, err
		}
		if err := emitMessageLifecycle(emit, "message.end", message); err != nil {
			return nil, err
		}
		ids = append(ids, item.ID)
	}
	return queued, emitEvent(emit, "run.input_applied", map[string]any{"turn": turn, "input_ids": ids})
}

// reportCompactionStarted 記錄並通知 Context 壓縮開始。
func reportCompactionStarted(logger *slog.Logger, emit EventSink, turn int, status ContextCompactionStatus) error {
	logger.Info("session context compaction started",
		"turn", turn,
		"trigger", status.Trigger,
		"estimated_tokens", status.EstimatedTokens,
		"reported_input_tokens", status.ReportedInputTokens,
		"trigger_tokens", status.TriggerTokens,
		"budget_tokens", status.Budget,
		"trigger_ratio", status.TriggerRatio,
		"history_characters", status.HistoryCharacters,
		"max_history_characters", status.MaxHistoryCharacters,
	)
	// trigger 讓介面說得出「為什麼壓縮」。少了它，使用者看到的就只是
	// 一個轉圈圈，而兩道閘門用的數字完全不同，猜不出是哪一道。
	return emitEvent(emit, "context.compaction.started", map[string]any{
		"trigger":                status.Trigger,
		"estimated_tokens":       status.EstimatedTokens,
		"reported_input_tokens":  status.ReportedInputTokens,
		"trigger_tokens":         status.TriggerTokens,
		"budget_tokens":          status.Budget,
		"trigger_ratio":          status.TriggerRatio,
		"history_characters":     status.HistoryCharacters,
		"max_history_characters": status.MaxHistoryCharacters,
	})
}

// trackPromptPrefix 與同一對話的上一次請求比對，並記下這一次供下次使用。
func (r *Runner) trackPromptPrefix(request domain.ModelRequest) promptPrefixReport {
	now := time.Now()
	current := fingerprintRequest(request)
	previous, found := r.prefixes.load(request.SessionID, now)
	r.prefixes.store(request.SessionID, current, now)
	if !found {
		return promptPrefixReport{Status: prefixFirst}
	}
	return comparePromptPrefix(previous, current)
}

// untrackPromptPrefix 還原被上游拒收的請求之前的紀錄；拒收的內容不會進入快取，不能當成下一次比對的依據。
func (r *Runner) untrackPromptPrefix(sessionID string, previous promptFingerprint, found bool) {
	if found {
		r.prefixes.store(sessionID, previous, time.Now())
		return
	}
	r.prefixes.drop(sessionID)
}

// textToolsOnly 判斷上游是否已在先前的 Run 拒絕過這個模型與思考程度的原生工具請求。
func (r *Runner) textToolsOnly(providerID, modelID, thinking string) bool {
	return r.Context != nil && r.Context.Capabilities != nil &&
		slices.Contains(r.Context.Capabilities.Capabilities(providerID, modelID).TextToolThinking, strings.TrimSpace(thinking))
}

// prefixLost 判斷這一輪是否換了模型或工具目錄；兩者排在歷史之前，換了就無法重用任何歷史。
func (r *Runner) prefixLost(sessionID, providerID, modelID string, tools []domain.ToolDefinition) bool {
	previous, found := r.prefixes.load(sessionID, time.Now())
	if !found {
		return false // 無法比對，例如服務剛重新啟動；上游可能仍保有快取。
	}
	current := fingerprintRequest(domain.ModelRequest{ProviderID: providerID, Model: modelID, Tools: tools})
	return previous.model != current.model || !slices.Equal(previous.tools, current.tools)
}

// modelEventForwarder 把 Provider 的串流事件轉成 Harness 事件。
func modelEventForwarder(emit EventSink, assistantID, turnID string, prefix promptPrefixReport, instructionStream *instructionTextStream, emitAssistantDelta func(string) error) ports.ModelEventSink {
	return func(event domain.ModelEvent) error {
		switch event.Type {
		case domain.ModelEventTextDelta:
			if instructionStream != nil {
				return instructionStream.Push(event.Delta, emitAssistantDelta)
			}
			return emitAssistantDelta(event.Delta)
		case domain.ModelEventThinkingDelta:
			return emitEvent(emit, "message.thinking_delta", map[string]any{"message_id": assistantID, "delta": event.Delta})
		case domain.ModelEventToolCallDelta:
			payload := map[string]any{"message_id": assistantID, "delta": event.Delta}
			if event.ToolCall != nil {
				payload["index"] = event.ToolCall.Index
				payload["tool_call_id"] = event.ToolCall.ID
				payload["tool_name"] = event.ToolCall.Name
			}
			return emitEvent(emit, "tool_call.delta", payload)
		case domain.ModelEventUsage:
			return emitEvent(emit, "turn.usage", map[string]any{"turn_id": turnID, "usage": event.Usage, "prompt_prefix": prefix})
		case domain.ModelEventProgress:
			return emitEvent(emit, "agent.progress", map[string]any{"message": event.Delta})
		default:
			return nil
		}
	}
}

// requestedModel 只在上游回報的名稱與要求不同時回傳要求的名稱。
func requestedModel(requested, reported string) string {
	if reported == "" || requested == reported {
		return ""
	}
	return requested
}

// internalPhaseAssistant 建立只供稽核、不顯示給使用者的 assistant 訊息。
// response 以指標傳入，讓 Usage 與抽出前一樣指向 Run 內的同一份回覆。
func internalPhaseAssistant(assistantID, sessionID, modelID string, response *domain.ModelResponse, phase string) domain.Message {
	return domain.Message{
		ID:                assistantID,
		SessionID:         sessionID,
		Role:              "assistant",
		Content:           strings.TrimSpace(response.Content),
		Reasoning:         strings.TrimSpace(response.Reasoning),
		ProviderID:        response.ProviderID,
		ProviderRequestID: response.ProviderRequestID,
		Model:             response.Model,
		RequestedModel:    requestedModel(modelID, response.Model),
		StopReason:        response.StopReason,
		Usage:             &response.Usage,
		Metadata: map[string]any{
			"internal": true,
			"phase":    phase,
		},
		CreatedAt: time.Now().UTC(),
	}
}

// temporaryProviderFailure 判斷模型請求是否因暫時性的問題中斷，稍後重送相同請求可能成功。
func temporaryProviderFailure(err error) bool {
	var failure interface{ TemporaryProviderFailure() bool }
	return errors.As(err, &failure) && failure.TemporaryProviderFailure()
}

// discardInterruptedReply 作廢輸出途中斷線的回覆並結束該回合。畫面已顯示的片段標為內部訊息，不會留在回答裡，
// 也不寫入 transcript。稍候再回傳：上游重新啟動或過載時，後續等待由轉接層的重試負責。
func (r *Runner) discardInterruptedReply(ctx context.Context, emit EventSink, ref turnReference, assistantID string, attempt int, response domain.ModelResponse) error {
	message := fmt.Sprintf("模型回覆在輸出途中斷線，正在重新要求這一輪的回覆（%d/%d）。先前的片段不採用，也沒有執行任何工具。", attempt, maxStreamInterruptions)
	if err := r.discardReply(ctx, emit, ref, assistantID, "reply_interrupted", message, response); err != nil {
		return err
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done(): // 由下一輪開頭統一處理取消與時間上限。
	case <-timer.C:
	}
	return nil
}

// discardReply 作廢這一輪的回覆並結束該回合，工具都還沒有派送；畫面已顯示的片段標為內部訊息，也不寫入 transcript。
func (r *Runner) discardReply(ctx context.Context, emit EventSink, ref turnReference, assistantID, phase, message string, response domain.ModelResponse) error {
	if err := emitEvent(emit, "message.end", map[string]any{"message": map[string]any{
		"id": assistantID, "session_id": ref.sessionID, "role": "assistant",
		"metadata": map[string]any{"internal": true, "phase": phase},
	}}); err != nil {
		return err
	}
	if err := emitEvent(emit, "agent.progress", map[string]any{"message": message}); err != nil {
		return err
	}
	return r.closeToollessTurn(ctx, emit, ref, phase, response)
}

// refusalNotice 是模型沒有自行說明時顯示給使用者的拒答內容。
func refusalNotice(refusal *domain.ModelRefusal) string {
	notice := "模型供應商的安全機制拒絕了這次要求，沒有產生回答。"
	if refusal != nil && strings.TrimSpace(refusal.Explanation) != "" {
		notice += "\n\n供應商說明：" + strings.TrimSpace(refusal.Explanation)
	}
	return notice + "\n\n原樣重送或在這段對話中繼續，通常會再次被拒。可以切換模型後按「重新提問」，或在新對話中改寫問題。"
}

// closeToollessTurn 結束一個沒有執行工具的回合：先保存 turn_finished，再發送 turn.end。
func (r *Runner) closeToollessTurn(ctx context.Context, emit EventSink, ref turnReference, status string, response domain.ModelResponse) error {
	if err := r.finishTurn(ctx, ref.sessionID, ref.operationID, ref.id, ref.number, ref.startedAt, status, 0, response, nil); err != nil {
		return err
	}
	return emitEvent(emit, "turn.end", map[string]any{"turn": ref.number, "turn_id": ref.id, "tool_result_count": 0})
}

// recordPlanCompletionCheck 記錄計畫完成度追問並結束該回合。
func (r *Runner) recordPlanCompletionCheck(ctx context.Context, emit EventSink, ref turnReference, plan domain.Plan, checks int, response domain.ModelResponse) error {
	if _, err := appendRecord(ctx, r.Sessions, ref.sessionID, domain.SessionEntryPlanCompletionCheck, map[string]any{
		"operation_id": ref.operationID, "turn_id": ref.id, "checks_performed": checks,
		"plan_id": plan.ID, "current_step_id": plan.CurrentStepID,
	}); err != nil {
		return err
	}
	if err := emitEvent(emit, "plan.completion_check", map[string]any{
		"plan_id": plan.ID, "current_step_id": plan.CurrentStepID, "checks_performed": checks,
	}); err != nil {
		return err
	}
	return r.closeToollessTurn(ctx, emit, ref, "plan_completion_check", response)
}

// recordCompletionCheck 記錄完成度追問並結束該回合。reason 為
// unresolved_tool_failure 時附上未解決的工具失敗，否則附上追問原因。
func (r *Runner) recordCompletionCheck(ctx context.Context, emit EventSink, logger *slog.Logger, ref turnReference, completion *completionTracker, reason string, response domain.ModelResponse) error {
	record := map[string]any{
		"operation_id":     ref.operationID,
		"turn_id":          ref.id,
		"checks_performed": completion.checks,
	}
	event := map[string]any{
		"turn":             ref.number,
		"checks_performed": completion.checks,
	}
	if reason == "unresolved_tool_failure" {
		unresolved := completion.unresolved()
		logger.Info("completion challenged",
			"turn", ref.number,
			"turn_id", ref.id,
			"unresolved_failures", len(unresolved),
			"checks_performed", completion.checks,
		)
		record["unresolved_failures"] = unresolved
		event["unresolved_failures"] = unresolved
	} else {
		logger.Info("completion challenged", "turn", ref.number, "turn_id", ref.id, "reason", reason, "checks_performed", completion.checks)
		record["reason"] = reason
		event["reason"] = reason
	}
	if _, err := appendRecord(ctx, r.Sessions, ref.sessionID, domain.SessionEntryCompletionCheck, record); err != nil {
		return err
	}
	if err := emitEvent(emit, "run.completion_check", event); err != nil {
		return err
	}
	return r.closeToollessTurn(ctx, emit, ref, "completion_check", response)
}

// announceToolGroup 依原順序寫完同一群組的開始記錄與事件，讓 transcript 與
// 事件流的順序不受併發影響。
func (r *Runner) announceToolGroup(ctx context.Context, sink *serializedSink, ref turnReference, group []domain.ToolCall) error {
	entries := make([]domain.SessionEntry, len(group))
	for i, call := range group {
		entries[i] = recordEntry(ref.sessionID, domain.SessionEntryToolStarted, map[string]any{
			"operation_id": ref.operationID,
			"turn_id":      ref.id,
			"tool_call_id": call.ID,
			"tool_name":    call.Name,
			"arguments":    valueutil.CloneMap(call.Arguments),
		})
	}
	// 不需要核准的工具緊接著就會寫入派送紀錄，兩者一起保存；等待核准前另外寫入。
	if !holdRecord(ctx, entries...) {
		if err := appendEntries(ctx, r.Sessions, ref.sessionID, entries, len(entries)); err != nil {
			return err
		}
	}
	for _, call := range group {
		if err := sink.emitEvent("tool.execution.start", map[string]any{
			"tool_call_id": call.ID,
			"tool_name":    call.Name,
			"arguments":    call.Arguments,
			"parallel":     len(group) > 1,
		}); err != nil {
			return err
		}
	}
	return nil
}

// recallAfterToolFailure 在同一個工具連續失敗時補做一次記憶檢索。第二個回傳值
// 表示是否召回到記憶；檢索本身失敗只記錄警告，不中斷 Run。
func (r *Runner) recallAfterToolFailure(ctx context.Context, session domain.Session, call domain.ToolCall, result domain.ToolExecution, operationID string, logger *slog.Logger, sink *serializedSink) (string, bool, error) {
	// 「這個錯以前遇過」是記憶最有價值的時刻，值得為它多打一次檢索。
	retry, recallErr := r.recallMemory(ctx, session, memory.FailureRecallQuery(call.Name, result.Content), operationID)
	if recallErr != nil {
		logger.Warn("failure-triggered memory recall failed", "tool_name", call.Name, "error", recallErr)
		return "", false, nil
	}
	if len(retry.Memories) == 0 {
		return "", false, nil
	}
	logger.Debug("failure-triggered memory recall", "tool_name", call.Name, "count", len(retry.Memories))
	if err := sink.emitEvent("memory.recalled", map[string]any{
		"count":      len(retry.Memories),
		"memory_ids": memoryIDs(retry.Memories),
		"truncated":  retry.Truncated,
		"trigger":    "tool_failure",
	}); err != nil {
		return retry.SystemPrompt, true, err
	}
	return retry.SystemPrompt, true, nil
}
