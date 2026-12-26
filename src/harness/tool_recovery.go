package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"maps"
	"strings"
	"time"
)

// toolAudit 是從稽核紀錄累積出的工具派送狀態。只保存呼叫的摘要，不保存參數或結果。
type toolAudit struct {
	// last 與 lastID 是讀到的最後一筆紀錄，下次由此接續。
	last   int64
	lastID string
	// pending 是已提出但還沒有結果的呼叫；結果可能在之後的紀錄出現。
	pending map[string]string
	// unknown 是結果確定未知的呼叫，之後的紀錄不能抹除它。
	unknown map[string]bool
}

// restoreUncertain 恢復未確認操作。紀錄只會往後附加，因此每個 Run 只需要讀取上次之後的部分；
// 長對話每次都從頭讀取，開始工作的時間會隨對話長度增加。
func (r *Runner) restoreUncertain(ctx context.Context, guard *toolLoopGuard, sessionID string) error {
	known, _ := r.toolAudits.load(sessionID, time.Now())
	audit, err := readToolAudit(ctx, r.Sessions, sessionID, known)
	if err != nil {
		return err
	}
	r.toolAudits.store(sessionID, audit, time.Now())
	guard.markUncertain(audit)
	return nil
}

func (g *toolLoopGuard) markUncertain(audit toolAudit) {
	for signature := range audit.unknown {
		g.uncertainSignatures[signature] = true
	}
	for _, signature := range audit.pending {
		g.uncertainSignatures[signature] = true
	}
}

// 以原始稽核紀錄恢復未確認操作，不依賴會被壓縮／撤回的模型檢視。
// 分頁只保存未確認呼叫的摘要，不把整份長任務載入記憶體。
//
// known 是上次的結果，不會被修改。接續之前先確認上次的最後一筆仍在原位，不符時從頭讀取，
// 避免紀錄被替換後沿用舊狀態。
func readToolAudit(ctx context.Context, repository ports.SessionRepository, sessionID string, known toolAudit) (toolAudit, error) {
	audit := toolAudit{last: known.last, lastID: known.lastID, pending: map[string]string{}, unknown: map[string]bool{}}
	if repository == nil {
		return audit, nil
	}
	maps.Copy(audit.pending, known.pending)
	maps.Copy(audit.unknown, known.unknown)
	resuming := known.last > 0
	cursor := known.last
	if resuming {
		cursor--
	}
	for {
		if err := ctx.Err(); err != nil {
			return toolAudit{}, err
		}
		entries, more, err := repository.ListEntriesPage(ctx, sessionID, cursor, 256)
		if err != nil {
			return toolAudit{}, err
		}
		if resuming {
			resuming = false
			if len(entries) == 0 || entries[0].Sequence != known.last || entries[0].ID != known.lastID {
				return readToolAudit(ctx, repository, sessionID, toolAudit{})
			}
			cursor, entries = known.last, entries[1:]
			if more && len(entries) == 0 {
				continue
			}
		}
		if more && len(entries) == 0 {
			return toolAudit{}, fmt.Errorf("%w: 工具稽核分頁宣告有後續資料但未回傳紀錄", domain.ErrConflict)
		}
		for _, entry := range entries {
			if entry.Sequence <= cursor {
				return toolAudit{}, fmt.Errorf("%w: 工具稽核分頁序號未遞增", domain.ErrConflict)
			}
			cursor = entry.Sequence
			audit.last, audit.lastID = entry.Sequence, entry.ID
			audit.observe(entry)
		}
		if !more {
			return audit, nil
		}
	}
}

func (a *toolAudit) observe(entry domain.SessionEntry) {
	if message := entry.Message; message != nil {
		for _, call := range message.ToolCalls {
			if previous := a.pending[call.ID]; previous != "" {
				a.unknown[previous] = true
			}
			a.pending[call.ID] = toolCallSignature(call)
		}
		if strings.EqualFold(message.Role, "tool") {
			if signature := a.pending[message.ToolCallID]; signature != "" && domain.ToolExecutionState(message.Metadata) == domain.ToolOutcomeUnknown {
				// 未知是已保存的事實；晚到或重複的成功訊息不能抹除它。
				a.unknown[signature] = true
			}
			delete(a.pending, message.ToolCallID)
		}
	}
	if entry.Type == domain.SessionEntryToolDispatched {
		id, _ := entry.Data["tool_call_id"].(string)
		signature, _ := entry.Data["call_signature"].(string)
		if id != "" && signature != "" {
			a.pending[id] = signature
		}
	}
}
