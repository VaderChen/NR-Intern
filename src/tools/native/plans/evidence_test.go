package plans

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

// evidencePages 記錄讀取筆數；full 模擬找不到 Run 起點，迫使驗證從頭讀取。
type evidencePages struct {
	ports.SessionRepository
	full   bool
	failed error
	read   int
}

func (p *evidencePages) ListEntriesPage(ctx context.Context, sessionID string, after int64, limit int) ([]domain.SessionEntry, bool, error) {
	entries, more, err := p.SessionRepository.ListEntriesPage(ctx, sessionID, after, limit)
	p.read += len(entries)
	return entries, more, err
}

func (p *evidencePages) LatestEntryOfType(ctx context.Context, sessionID, entryType string) (domain.SessionEntry, error) {
	if p.failed != nil {
		return domain.SessionEntry{}, p.failed
	}
	if p.full {
		return domain.SessionEntry{}, domain.ErrNotFound
	}
	return p.SessionRepository.LatestEntryOfType(ctx, sessionID, entryType)
}

// 只讀取這個 Run 的紀錄，結論必須與從頭讀取完全相同：不論驗證從哪個 Run 開始、
// 證據是否過期，以及驗證後是否又改變了外部狀態。
func TestEvidenceFromTheCurrentRunMatchesAFullScan(t *testing.T) {
	ctx := context.Background()
	random := rand.New(rand.NewSource(11))
	accepted, rejected, shorter := 0, 0, 0
	for range 30 {
		store, err := filestore.NewSessionRepository(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		session, err := store.Create(ctx, "agent", domain.CreateSessionInput{Title: "合成"})
		if err != nil {
			t.Fatal(err)
		}
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		var entries []domain.SessionEntry
		for index := range 60 {
			at := base.Add(time.Duration(index) * time.Second)
			if index%20 == 0 {
				entries = append(entries, domain.SessionEntry{ID: fmt.Sprint("run-", index), Type: domain.SessionEntryOperationStarted, CreatedAt: at})
				continue
			}
			state := domain.ToolSucceeded
			if random.Intn(6) == 0 {
				state = domain.ToolFailed
			}
			entries = append(entries, domain.SessionEntry{ID: fmt.Sprint("entry-", index), Type: domain.SessionEntryMessage, CreatedAt: at, Message: &domain.Message{
				ID: fmt.Sprint("message-", index), Role: "tool", ToolCallID: fmt.Sprint("call-", index), ToolName: "file_read", Content: fmt.Sprint("結果 ", index), CreatedAt: at,
				Metadata: map[string]any{"tool_read_only": random.Intn(12) != 0, "execution_state": state},
			}})
		}
		if _, err := store.AppendEntries(ctx, session.ID, entries); err != nil {
			t.Fatal(err)
		}
		for range 12 {
			since := base.Add(time.Duration(random.Intn(60)) * time.Second)
			plan := domain.Plan{Steps: []domain.PlanStep{{ID: "step", VerificationStartedAt: &since}}}
			invocation := tools.Invocation{Session: session, Call: domain.ToolCall{Arguments: map[string]any{
				"step_id": "step", "evidence_tool_call_ids": []any{fmt.Sprint("call-", 45+random.Intn(15))},
			}}}
			quick, full := &evidencePages{SessionRepository: store}, &evidencePages{SessionRepository: store, full: true}
			got, gotErr := (&UpdateStepTool{Sessions: quick}).verifyEvidence(ctx, invocation, plan)
			want, wantErr := (&UpdateStepTool{Sessions: full}).verifyEvidence(ctx, invocation, plan)
			if !reflect.DeepEqual(got, want) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
				t.Fatalf("since=%v：%v %v，從頭讀取為 %v %v", since, got, gotErr, want, wantErr)
			}
			if gotErr == nil {
				accepted++
			} else {
				rejected++
			}
			if quick.read < full.read {
				shorter++
			}
		}
	}
	if accepted == 0 || rejected == 0 || shorter == 0 {
		t.Fatalf("情境不足：採用 %d、拒絕 %d、縮短 %d", accepted, rejected, shorter)
	}
}

func TestEvidenceReportsStorageFailure(t *testing.T) {
	since := time.Now()
	failure := errors.New("synthetic storage failure")
	_, err := (&UpdateStepTool{Sessions: &evidencePages{failed: failure}}).verifyEvidence(context.Background(),
		tools.Invocation{Call: domain.ToolCall{Arguments: map[string]any{"step_id": "step", "evidence_tool_call_ids": []any{"call"}}}},
		domain.Plan{Steps: []domain.PlanStep{{ID: "step", VerificationStartedAt: &since}}})
	if !errors.Is(err, failure) {
		t.Fatalf("err = %v", err)
	}
}
