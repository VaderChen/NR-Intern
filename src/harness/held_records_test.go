package harness

import (
	"AgenticService/src/approval"
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// batchSessions 額外支援一次寫入多筆，並記下每次寫入的紀錄類型。
type batchSessions struct {
	*memorySessions
	writes [][]string
	reject bool
}

func (s *batchSessions) note(entries ...domain.SessionEntry) {
	var types []string
	for _, entry := range entries {
		types = append(types, entry.Type)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, types)
}

func (s *batchSessions) AppendEntry(ctx context.Context, sessionID string, entry domain.SessionEntry) (domain.SessionEntry, error) {
	saved, err := s.memorySessions.AppendEntry(ctx, sessionID, entry)
	if err == nil {
		s.note(entry)
	}
	return saved, err
}

func (s *batchSessions) AppendEntries(ctx context.Context, sessionID string, entries []domain.SessionEntry) ([]domain.SessionEntry, error) {
	if s.reject {
		return nil, domain.ErrInvalidInput
	}
	saved := make([]domain.SessionEntry, 0, len(entries))
	for _, entry := range entries {
		value, err := s.memorySessions.AppendEntry(ctx, sessionID, entry)
		if err != nil {
			return nil, err
		}
		saved = append(saved, value)
	}
	s.note(entries...)
	return saved, nil
}

func (s *memorySessions) types() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var types []string
	for _, entry := range s.entries {
		types = append(types, entry.Type)
	}
	return types
}

func heldRun(t *testing.T, sessions *memorySessions, batch *batchSessions, configure func(*Runner, *fakeTools, context.CancelFunc)) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tools := &fakeTools{definitions: []domain.ToolDefinition{{Name: "shell_exec", RequiresPermission: true}}}
	model := &scriptedModel{responses: []domain.ModelResponse{
		{ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "shell_exec", Arguments: map[string]any{"command": "ls"}}}},
		{Content: "完成。"},
	}}
	runner := newTestRunner(sessions, model, tools)
	if batch != nil {
		runner.Sessions, runner.Context.Sessions = batch, batch
	}
	if configure != nil {
		configure(runner, tools, cancel)
	}
	_, err := runner.Run(ctx, Input{RunID: "run_held", Session: testSession(), UserInput: "列出目錄"}, nil)
	return err
}

// 合併寫入不能改變紀錄的內容與順序；派送意圖必須在工具執行前寫入，並與相鄰標記共用一次寫入。
func TestHeldRecordsKeepOrderAndShareWrites(t *testing.T) {
	plain := newMemorySessions(testSession())
	if err := heldRun(t, plain, nil, nil); err != nil {
		t.Fatal(err)
	}
	want := plain.types()
	for _, reject := range []bool{false, true} {
		batch := &batchSessions{memorySessions: newMemorySessions(testSession()), reject: reject}
		dispatched := false
		if err := heldRun(t, batch.memorySessions, batch, func(_ *Runner, tools *fakeTools, _ context.CancelFunc) {
			tools.execute = func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
				types := batch.types()
				dispatched = types[len(types)-1] == domain.SessionEntryToolDispatched && slices.Contains(types, domain.SessionEntryToolStarted)
				return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
			}
		}); err != nil {
			t.Fatal(err)
		}
		if got := batch.types(); !slices.Equal(got, want) {
			t.Fatalf("紀錄順序改變（拒絕整批 %v）：\n%v\n%v", reject, got, want)
		}
		if !dispatched {
			t.Fatal("工具執行時派送意圖尚未寫入")
		}
		if reject {
			continue
		}
		for _, pair := range [][2]string{
			{domain.SessionEntryOperationStarted, domain.SessionEntryMessage},
			{domain.SessionEntryToolStarted, domain.SessionEntryToolDispatched},
			{domain.SessionEntryTurnFinished, domain.SessionEntryTurnStarted},
			{domain.SessionEntryTurnFinished, domain.SessionEntryOperationFinished},
		} {
			if !slices.ContainsFunc(batch.writes, func(types []string) bool {
				first := slices.Index(types, pair[0])
				return first >= 0 && first+1 < len(types) && types[first+1] == pair[1]
			}) {
				t.Errorf("%v 沒有共用一次寫入：%v", pair, batch.writes)
			}
		}
	}
}

// contractTools 額外提供派送前的契約核對。
type contractTools struct{ *fakeTools }

func (t contractTools) ResolveDefinition(_ context.Context, _ domain.Session, name string) (domain.ToolDefinition, error) {
	for _, definition := range t.definitions {
		if definition.Name == name {
			return definition, nil
		}
	}
	return domain.ToolDefinition{}, domain.ErrNotFound
}

// 平行讀取本機檔案時，派送意圖與結果共用一次寫入，順序不變；其他工具執行時意圖必須已寫入。
// 執行到一半中斷時少掉的意圖不影響復原，沒有結果的呼叫仍視為未確認。
func TestLocalReadsShareOneWrite(t *testing.T) {
	for _, test := range []struct {
		definition domain.ToolDefinition
		held       bool
	}{
		{domain.ToolDefinition{Name: "file_read", Category: "files", ReadOnly: true}, true},
		{domain.ToolDefinition{Name: "file_write", Category: "files"}, false},
		{domain.ToolDefinition{Name: "wait_for", Category: "system", ReadOnly: true}, false},
		{domain.ToolDefinition{Name: "mcp__remote__read", Category: "files", ReadOnly: true}, false},
	} {
		t.Run(test.definition.Name, func(t *testing.T) {
			var calls []domain.ToolCall
			for _, id := range []string{"call_1", "call_2", "call_3"} {
				calls = append(calls, domain.ToolCall{ID: id, Name: test.definition.Name, Arguments: map[string]any{"path": id}})
			}
			batch := &batchSessions{memorySessions: newMemorySessions(testSession())}
			var mu sync.Mutex
			written, audited := true, 0
			tools := contractTools{&fakeTools{definitions: []domain.ToolDefinition{test.definition}, execute: func(ctx context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
				mu.Lock()
				defer mu.Unlock()
				batch.mu.Lock()
				written = written && slices.ContainsFunc(batch.entries, func(entry domain.SessionEntry) bool {
					return entry.Type == domain.SessionEntryToolDispatched && entry.Data["tool_call_id"] == call.ID
				})
				batch.mu.Unlock()
				// 此刻中斷，下一個 Run 只看得到已寫入的紀錄。
				audit, err := readToolAudit(ctx, batch, "session_test", toolAudit{})
				if err != nil {
					t.Error(err)
				}
				if audit.pending[call.ID] == toolCallSignature(call) {
					audited++
				}
				return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: "ok"}, nil
			}}}
			runner := newTestRunner(batch.memorySessions, &scriptedModel{responses: []domain.ModelResponse{{ToolCalls: calls}, {Content: "完成。"}}}, tools.fakeTools)
			runner.Sessions, runner.Context.Sessions, runner.Tools = batch, batch, tools
			if _, err := runner.Run(context.Background(), Input{RunID: "run_reads", Session: testSession(), UserInput: "讀取檔案"}, nil); err != nil {
				t.Fatal(err)
			}
			if audited != len(calls) {
				t.Errorf("中斷後只有 %d 個呼叫視為未確認", audited)
			}
			if written == test.held {
				t.Errorf("執行時意圖已寫入 = %v", written)
			}
			writes := 0
			for _, types := range batch.writes {
				if slices.Contains(types, domain.SessionEntryToolDispatched) {
					writes++
				}
			}
			if test.held != (writes == 1) {
				t.Errorf("派送意圖分 %d 次寫入", writes)
			}
			if got := slices.DeleteFunc(batch.types(), func(value string) bool {
				return value != domain.SessionEntryToolDispatched && value != domain.SessionEntryToolFinished
			}); test.held && !slices.Equal(got[:3], []string{domain.SessionEntryToolDispatched, domain.SessionEntryToolDispatched, domain.SessionEntryToolDispatched}) || len(got) != 6 {
				t.Errorf("紀錄順序不符：%v", got)
			}
		})
	}
}

// 等待核准前必須先寫入已成立的紀錄；中途取消時，暫存的標記仍由收尾寫入帶上。
func TestHeldRecordsAreFlushedBeforeWaiting(t *testing.T) {
	batch := &batchSessions{memorySessions: newMemorySessions(testSession())}
	coordinator := approval.NewCoordinator([]string{"shell_exec"})
	waiting := make(chan []string, 1)
	err := heldRun(t, batch.memorySessions, batch, func(runner *Runner, _ *fakeTools, cancel context.CancelFunc) {
		runner.Approvals = &observedApprovals{Coordinator: coordinator, before: func() { waiting <- batch.types(); cancel() }}
	})
	if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("取消後的錯誤 = %v", err)
	}
	if types := <-waiting; types[len(types)-1] != domain.SessionEntryToolStarted {
		t.Fatalf("等待核准時尚未寫入工具開始：%v", types)
	}
	types := batch.types()
	if types[0] != domain.SessionEntryOperationStarted || types[len(types)-1] != domain.SessionEntryOperationFinished || slices.Contains(types, domain.SessionEntryToolDispatched) {
		t.Fatalf("取消後的紀錄不完整：%v", types)
	}

	ctx, cancel := context.WithCancel(withHeldRecords(context.Background()))
	holdRecord(ctx, recordEntry("session_test", domain.SessionEntryTurnFinished, nil))
	cancel()
	target := &batchSessions{memorySessions: newMemorySessions(testSession())}
	if _, err := appendEntry(ctx, target, "session_test", recordEntry("session_test", domain.SessionEntryTurnStarted, nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消仍寫入：%v", err)
	}
	if _, err := appendEntry(context.WithoutCancel(ctx), target, "session_test", recordEntry("session_test", domain.SessionEntryOperationFinished, nil)); err != nil {
		t.Fatal(err)
	}
	if got := target.types(); !slices.Equal(got, []string{domain.SessionEntryTurnFinished, domain.SessionEntryOperationFinished}) {
		t.Fatalf("收尾沒有帶上暫存的標記：%v", got)
	}
}

type observedApprovals struct {
	*approval.Coordinator
	before func()
}

func (a *observedApprovals) Wait(ctx context.Context, id string) (domain.ToolApprovalDecision, error) {
	a.before()
	return a.Coordinator.Wait(ctx, id)
}

// markerModel 在模型請求期間才放行回合標記的寫入；依序等待的實作會在這裡逾時。
type markerModel struct {
	*scriptedModel
	started chan struct{}
	stopped error
}

func (m *markerModel) Stream(ctx context.Context, request domain.ModelRequest, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	select {
	case m.started <- struct{}{}:
	default:
	}
	if m.stopped != nil {
		<-ctx.Done()
		return domain.ModelResponse{}, ctx.Err()
	}
	return m.scriptedModel.Stream(ctx, request, sink)
}

type markerSessions struct {
	*batchSessions
	started chan struct{}
	fail    error
}

func (s *markerSessions) wait(ctx context.Context, entries []domain.SessionEntry) error {
	if !slices.ContainsFunc(entries, func(entry domain.SessionEntry) bool { return entry.Type == domain.SessionEntryTurnStarted }) {
		return nil
	}
	select {
	case <-s.started:
		return errors.Join(s.fail, ctx.Err())
	case <-time.After(5 * time.Second):
		return errors.New("模型請求沒有在標記落盤前送出")
	}
}

func (s *markerSessions) AppendEntry(ctx context.Context, sessionID string, entry domain.SessionEntry) (domain.SessionEntry, error) {
	if err := s.wait(ctx, []domain.SessionEntry{entry}); err != nil {
		return domain.SessionEntry{}, err
	}
	return s.batchSessions.AppendEntry(ctx, sessionID, entry)
}

func (s *markerSessions) AppendEntries(ctx context.Context, sessionID string, entries []domain.SessionEntry) ([]domain.SessionEntry, error) {
	if err := s.wait(ctx, entries); err != nil {
		return nil, err
	}
	return s.batchSessions.AppendEntries(ctx, sessionID, entries)
}

// 回合標記與模型請求同時寫入：請求不等待落盤，紀錄順序不變；標記寫不進去時取消請求並回報原因。
func TestTurnMarkersAreWrittenDuringTheRequest(t *testing.T) {
	failure := errors.New("磁碟空間不足")
	for name, fail := range map[string]error{"寫入成功": nil, "寫入失敗": failure} {
		t.Run(name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			sessions := &memorySessions{}
			store := &markerSessions{batchSessions: &batchSessions{memorySessions: sessions}, started: started, fail: fail}
			err := heldRun(t, sessions, nil, func(runner *Runner, _ *fakeTools, _ context.CancelFunc) {
				runner.Model = &markerModel{scriptedModel: runner.Model.(*scriptedModel), started: started, stopped: fail}
				runner.Sessions, runner.Context.Sessions = store, store
			})
			if !errors.Is(err, fail) {
				t.Fatalf("err = %v", err)
			}
			if fail != nil {
				return
			}
			var order []string
			for _, entry := range sessions.types() {
				if entry == domain.SessionEntryTurnStarted || entry == domain.SessionEntryTurnFinished || entry == domain.SessionEntryMessage || entry == domain.SessionEntryToolDispatched {
					order = append(order, entry)
				}
			}
			want := []string{"message", "turn_started", "message", "tool_dispatched", "message", "turn_finished", "turn_started", "message", "turn_finished"}
			if !slices.Equal(order, want) {
				t.Fatalf("紀錄順序 = %v", order)
			}
		})
	}
}

// 使用者在請求途中取消時，已經成立的回合標記仍要寫入，而且排在取消的紀錄之前。
func TestTurnMarkersSurviveCancellation(t *testing.T) {
	started := make(chan struct{}, 1)
	sessions := &memorySessions{}
	store := &markerSessions{batchSessions: &batchSessions{memorySessions: sessions}, started: started}
	err := heldRun(t, sessions, nil, func(runner *Runner, _ *fakeTools, cancel context.CancelFunc) {
		runner.Model = cancelingModel{started: started, cancel: cancel}
		runner.Sessions, runner.Context.Sessions = store, store
	})
	if !errors.Is(err, domain.ErrCanceled) {
		t.Fatalf("err = %v", err)
	}
	types := sessions.types()
	begin, finished := slices.Index(types, domain.SessionEntryTurnStarted), slices.Index(types, domain.SessionEntryTurnFinished)
	if begin < 0 || finished < begin {
		t.Fatalf("取消後的紀錄 = %v", types)
	}
}

// cancelingModel 先取消 Run，再放行標記的寫入。
type cancelingModel struct {
	started chan struct{}
	cancel  context.CancelFunc
}

func (m cancelingModel) Stream(ctx context.Context, _ domain.ModelRequest, _ ports.ModelEventSink) (domain.ModelResponse, error) {
	m.cancel()
	m.started <- struct{}{}
	<-ctx.Done()
	return domain.ModelResponse{}, ctx.Err()
}
