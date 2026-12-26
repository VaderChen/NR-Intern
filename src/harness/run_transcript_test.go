package harness

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

// countingSessions 記錄每次讀取回傳的筆數。
type countingSessions struct {
	*memorySessions
	read int
}

func (s *countingSessions) ListEntriesAfter(ctx context.Context, sessionID string, after int64) ([]domain.SessionEntry, error) {
	entries, err := s.memorySessions.ListEntriesAfter(ctx, sessionID, after)
	s.read += len(entries)
	return entries, err
}

// 任意附加、撤回與壓縮之後，增量讀取必須與每次重讀整份紀錄相同。
func TestRunTranscriptMatchesFullRead(t *testing.T) {
	for seed := range uint64(60) {
		random := rand.New(rand.NewPCG(seed, 1))
		session := testSession()
		sessions := &countingSessions{memorySessions: newMemorySessions(session)}
		manager := &ContextManager{Sessions: sessions}
		ctx := withRunTranscript(context.Background())
		var ids []string
		through, last := int64(0), int64(0)
		appendEntry := func(entry domain.SessionEntry) {
			saved, err := sessions.AppendEntry(context.Background(), session.ID, entry)
			if err != nil {
				t.Fatal(err)
			}
			last = saved.Sequence
		}
		for step := range 80 {
			for range random.IntN(4) {
				switch action := random.IntN(12); {
				case action == 0 && len(ids) > 0:
					// 可能指向已壓縮、已撤回或仍有效的訊息。
					appendEntry(domain.SessionEntry{Type: domain.SessionEntryMessagesRetracted, Data: map[string]any{"from_message_id": ids[random.IntN(len(ids))]}})
				case action == 1:
					through = min(last, through+int64(random.IntN(6)))
				case action == 2:
					appendEntry(domain.SessionEntry{Type: domain.SessionEntryTurnStarted})
				default:
					id := fmt.Sprintf("m%d_%d", step, len(ids))
					ids = append(ids, id)
					appendEntry(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: id, Role: []string{"user", "assistant", "tool"}[random.IntN(3)], Content: id,
						ToolCalls: []domain.ToolCall{{ID: "c" + id, Name: "tool", Arguments: map[string]any{"value": id}}}}})
				}
			}
			got, err := manager.historyMessages(ctx, session.ID, through)
			if err != nil {
				t.Fatal(err)
			}
			want, err := manager.historyMessages(context.Background(), session.ID, through)
			if err != nil {
				t.Fatal(err)
			}
			if len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d 第 %d 步（起點 %d）不同：%d 則與 %d 則", seed, step, through, len(got), len(want))
			}
		}
	}
}

// 沿用的壓縮紀錄必須與每次重讀相同：Run 期間新增的壓縮、涵蓋範圍改變，以及撤回都要反映。
func TestConversationMatchesFullRead(t *testing.T) {
	compactions := 0
	for seed := range uint64(60) {
		random := rand.New(rand.NewPCG(seed, 2))
		session := testSession()
		sessions := newMemorySessions(session)
		manager := &ContextManager{Sessions: sessions}
		ctx := withRunTranscript(context.Background())
		var ids []string
		last := int64(0)
		for step := range 80 {
			for range random.IntN(3) {
				entry := domain.SessionEntry{Type: domain.SessionEntryTurnStarted}
				switch action := random.IntN(12); {
				case action == 0 && len(ids) > 0:
					entry = domain.SessionEntry{Type: domain.SessionEntryMessagesRetracted, Data: map[string]any{"from_message_id": ids[random.IntN(len(ids))]}}
				case action == 1 && last > 0:
					compactions++
					entry = domain.SessionEntry{Type: domain.SessionEntryCompaction, Data: map[string]any{"summary": fmt.Sprint("摘要 ", compactions), "through_sequence": random.Int64N(last) + 1}}
				case action > 2:
					id := fmt.Sprintf("m%d_%d", step, len(ids))
					ids = append(ids, id)
					entry = domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: id, Role: "user", Content: id}}
				}
				saved, err := sessions.AppendEntry(context.Background(), session.ID, entry)
				if err != nil {
					t.Fatal(err)
				}
				last = saved.Sequence
			}
			state, messages, err := manager.conversation(ctx, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantState, wantMessages, err := manager.conversation(context.Background(), session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if state != wantState || len(messages)+len(wantMessages) > 0 && !reflect.DeepEqual(messages, wantMessages) {
				t.Fatalf("seed %d 第 %d 步不同：%+v 與 %+v；%d 則與 %d 則", seed, step, state, wantState, len(messages), len(wantMessages))
			}
		}
	}
	if compactions < 60 {
		t.Fatalf("只測到 %d 次壓縮", compactions)
	}
}

func TestPromptSectionsRebuildOnlyWhenChanged(t *testing.T) {
	var kept promptSections
	if got := kept.join(); got != joinPromptSections() {
		t.Fatalf("空的組合為 %q", got)
	}
	for _, values := range [][]string{{"甲", "", "乙"}, {"甲", "", "乙"}, {"甲", "乙"}, {"甲"}, {}, {"丙", "乙"}} {
		if got, want := kept.join(values...), joinPromptSections(values...); got != want {
			t.Errorf("%q 組合為 %q，應為 %q", values, got, want)
		}
	}
}

// 長 Run 每筆紀錄只解碼一次；各輪送出的歷史與整份重讀一致，保留的訊息也沒有被後續步驟改寫。
func TestRunReadsEachEntryOnce(t *testing.T) {
	session := testSession()
	sessions := &countingSessions{memorySessions: newMemorySessions(session)}
	calls := 0
	model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
		fresh, err := (&ContextManager{Sessions: sessions.memorySessions}).historyMessages(context.Background(), session.ID, 0)
		if err != nil {
			t.Error(err)
		}
		if request.UserPrompt != "" {
			// 第一輪的使用者訊息分開送出，不在歷史裡。
			fresh = fresh[:len(fresh)-1]
		}
		shaped, _ := shapeToolResults(sequencedToMessages(repairToolCallPairs(fresh)), 24_000)
		got, _ := json.Marshal(request.History)
		want, _ := json.Marshal(shaped)
		if len(request.History)+len(shaped) > 0 && string(got) != string(want) {
			t.Errorf("第 %d 輪送出的歷史與紀錄不同", calls+1)
		}
		if calls++; calls > 25 {
			return domain.ModelResponse{Content: "完成"}, nil
		}
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: fmt.Sprint("call_", calls), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprint(calls)}}}}, nil
	}}
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}}, execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: call.ID + strings.Repeat("資料", 700)}, nil
	}}
	runner := newTestRunner(sessions.memorySessions, &scriptedModel{}, tools)
	runner.Model, runner.Sessions, runner.ToolCallMode = model, sessions, ToolCallModeNative
	runner.Budget = domain.RunBudget{MaxTurns: 40}
	runner.Context = &ContextManager{Model: model, Sessions: sessions}
	if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: longRunRequest}, nil); err != nil {
		t.Fatal(err)
	}
	if calls <= 25 || sessions.read > len(sessions.entries) {
		t.Errorf("%d 輪共讀取 %d 筆，紀錄只有 %d 筆", calls, sessions.read, len(sessions.entries))
	}
}

// 過長的工具結果只截短一次，之後各輪沿用同一份文字；上限改變時從 transcript 重新截短原文。
func TestRunTranscriptKeepsShapedResults(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	add := func(id string) {
		for _, message := range []domain.Message{
			{ID: "a" + id, Role: "assistant", ToolCalls: []domain.ToolCall{{ID: id, Name: "query"}}},
			{ID: "t" + id, Role: "tool", ToolCallID: id, ToolName: "query", Content: id + strings.Repeat("資料", 5_000)},
		} {
			if _, err := sessions.AppendEntry(context.Background(), session.ID, domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &message}); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("1")
	manager := &ContextManager{Sessions: sessions}
	ctx := withRunTranscript(context.Background())
	read := func(ctx context.Context, limit int) []sequencedMessage {
		t.Helper()
		_, messages, err := manager.shapedConversation(ctx, session.ID, limit)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Clone(messages)
	}
	first := read(ctx, 4_000)
	add("2")
	for _, limit := range []int{4_000, 4_000, 2_000, 6_000, 50_000, 4_000} {
		got := read(ctx, limit)
		if want := read(context.Background(), limit); !reflect.DeepEqual(got, want) {
			t.Fatalf("上限 %d 的內容與重新讀取不同", limit)
		}
		if limit == 4_000 && got[1].Message.Content != first[1].Message.Content {
			t.Fatal("同一則結果的內容不可在各輪之間改變")
		}
	}
	kept := ctx.Value(runTranscriptKey{}).(*runTranscript)
	if text := kept.messages[1].Message.Content; len([]rune(text)) > 5_000 {
		t.Fatalf("Run 內仍保留 %d 字的原文", len([]rune(text)))
	}
	if again := read(ctx, 4_000); unsafe.StringData(again[1].Message.Content) != unsafe.StringData(kept.messages[1].Message.Content) {
		t.Fatal("相同上限應沿用同一份文字")
	}
}
