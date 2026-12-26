package harness

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"testing"

	"AgenticService/src/domain"
)

// auditPages 記錄每次讀取的起點與實際讀到的筆數。
type auditPages struct {
	*memorySessions
	read int
	fail error
}

func (p *auditPages) ListEntriesPage(ctx context.Context, sessionID string, after int64, limit int) ([]domain.SessionEntry, bool, error) {
	if p.fail != nil {
		return nil, false, p.fail
	}
	entries, more, err := p.memorySessions.ListEntriesPage(ctx, sessionID, after, limit)
	p.read += len(entries)
	return entries, more, err
}

func uncertainAfter(t *testing.T, runner *Runner) map[string]bool {
	t.Helper()
	guard := newToolLoopGuard(nil)
	if err := runner.restoreUncertain(context.Background(), guard, testSession().ID); err != nil {
		t.Fatal(err)
	}
	return guard.uncertainSignatures
}

// 接續讀取必須與每次從頭讀取得到相同結果，包含跨 Run 才出現的結果與重複使用的呼叫 ID。
func TestToolAuditResumesWithTheSameResultAsAFullScan(t *testing.T) {
	random := rand.New(rand.NewSource(7))
	for round := range 40 {
		sessions := newMemorySessions(testSession())
		resumed := &Runner{Sessions: sessions}
		for step := range 60 {
			id := fmt.Sprintf("call-%d", random.Intn(6))
			call := domain.ToolCall{ID: id, Name: "mutate", Arguments: map[string]any{"target": random.Intn(4)}}
			entry := domain.SessionEntry{ID: fmt.Sprintf("entry-%d", step), Type: domain.SessionEntryMessage}
			switch random.Intn(5) {
			case 0:
				message := assistantWithCalls(entry.ID, call)
				entry.Message = &message
			case 1:
				entry.Type, entry.Data = domain.SessionEntryToolDispatched, map[string]any{"tool_call_id": id, "call_signature": toolCallSignature(call)}
			case 2:
				entry.Message = &domain.Message{Role: "tool", ToolCallID: id, Metadata: map[string]any{"execution_state": domain.ToolOutcomeUnknown}}
			case 3:
				entry.Message = &domain.Message{Role: "tool", ToolCallID: id, Metadata: map[string]any{"execution_state": domain.ToolSucceeded}}
			case 4:
				entry.Message = &domain.Message{Role: "user", Content: "繼續"}
			}
			if _, err := sessions.AppendEntry(context.Background(), testSession().ID, entry); err != nil {
				t.Fatal(err)
			}
			if random.Intn(3) > 0 {
				continue
			}
			got, want := uncertainAfter(t, resumed), uncertainAfter(t, &Runner{Sessions: sessions})
			if !maps.Equal(got, want) {
				t.Fatalf("第 %d 輪第 %d 筆：接續 %v，從頭讀取 %v", round, step, got, want)
			}
		}
	}
}

func TestToolAuditReadsOnlyNewEntries(t *testing.T) {
	sessions := &auditPages{memorySessions: newMemorySessions(testSession())}
	runner := &Runner{Sessions: sessions}
	add := func(id string) {
		if _, err := sessions.AppendEntry(context.Background(), testSession().ID, domain.SessionEntry{ID: id, Type: domain.SessionEntryMessage, Message: &domain.Message{Role: "user"}}); err != nil {
			t.Fatal(err)
		}
	}
	for index := range 700 {
		add(fmt.Sprint("old-", index))
	}
	uncertainAfter(t, runner)
	if sessions.read != 700 {
		t.Fatalf("第一次讀取 %d 筆", sessions.read)
	}
	add("new")
	sessions.read = 0
	uncertainAfter(t, runner)
	// 上次的最後一筆用來確認位置，再加上新的一筆。
	if sessions.read != 2 {
		t.Fatalf("第二次讀取 %d 筆，只應讀取新增的部分", sessions.read)
	}

	// 讀取失敗時保留原本的進度，下次仍從正確位置接續。
	add("later")
	sessions.fail = errors.New("synthetic read failure")
	if err := runner.restoreUncertain(context.Background(), newToolLoopGuard(nil), testSession().ID); !errors.Is(err, sessions.fail) {
		t.Fatalf("err = %v", err)
	}
	sessions.fail, sessions.read = nil, 0
	uncertainAfter(t, runner)
	if sessions.read != 2 {
		t.Fatalf("失敗後讀取 %d 筆", sessions.read)
	}
}

// 上次的最後一筆不在原位時，代表紀錄已被替換，不能沿用舊狀態。
func TestToolAuditRescansReplacedTranscript(t *testing.T) {
	call := domain.ToolCall{ID: "call", Name: "mutate", Arguments: map[string]any{"target": "A"}}
	for _, length := range []int{0, 1, 3} {
		sessions := newMemorySessions(testSession())
		runner := &Runner{Sessions: sessions}
		appendTestMessage(t, sessions, domain.Message{Role: "user"})
		appendTestMessage(t, sessions, assistantWithCalls("assistant", call))
		if got := uncertainAfter(t, runner); !got[toolCallSignature(call)] {
			t.Fatal("未完成的呼叫沒有標為未知")
		}
		sessions.entries, sessions.sequence = nil, 0
		for index := range length {
			if _, err := sessions.AppendEntry(context.Background(), testSession().ID, domain.SessionEntry{ID: fmt.Sprint("replaced-", index), Type: domain.SessionEntryMessage, Message: &domain.Message{Role: "user"}}); err != nil {
				t.Fatal(err)
			}
		}
		if got := uncertainAfter(t, runner); len(got) != 0 {
			t.Fatalf("替換成 %d 筆後仍沿用舊狀態：%v", length, got)
		}
	}
}
