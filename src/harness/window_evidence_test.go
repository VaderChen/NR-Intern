package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// unreportedServer 模擬不提供視窗大小的伺服器：依指定方式處理過長的輸入，並回報實際採用的長度。
type unreportedServer struct {
	window   int
	truncate bool
	reads    int

	sizes             []int
	overflows         int
	summaries         int
	separateSummaries int
	// searched 模擬上游執行網路搜尋：輸入量是多次推論的合計。
	searched bool
}

func (s *unreportedServer) Capabilities(string, string) domain.ModelCapabilities {
	return domain.ModelCapabilities{ReusesPrefix: true}
}

func (s *unreportedServer) Stream(_ context.Context, request domain.ModelRequest, _ ports.ModelEventSink) (domain.ModelResponse, error) {
	size := 0
	for _, text := range []string{request.SystemPrompt, request.HostPrompt, request.ToolPrompt, request.PhasePrompt, request.ContextPrompt, request.UserPrompt} {
		size += utf8.RuneCountInString(text)
	}
	for _, message := range request.History {
		size += utf8.RuneCountInString(message.Content)
	}
	if s.window > 0 && size > s.window {
		s.overflows++
		if !s.truncate {
			return domain.ModelResponse{}, inputRejection{rejected: true}
		}
		size = s.window
	}
	s.sizes = append(s.sizes, size)
	usage := domain.Usage{InputTokens: size, OutputTokens: 10}
	if s.searched {
		usage.InputTokens, usage.RequestTokens, usage.WebSearches = size*3, size, 1
	}
	if request.Metadata["phase"] == "context_compaction" {
		s.summaries++
		if len(request.History) < 4 {
			s.separateSummaries++
		}
		return domain.ModelResponse{Content: cachedSummaryOpen + "先前讀取了幾個檔案，繼續讀取其餘檔案。" + cachedSummaryClose, Usage: usage}, nil
	}
	if s.reads > 0 {
		s.reads--
		id := fmt.Sprintf("call-%d", len(s.sizes)+s.overflows)
		return domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: id, Name: "file_read", Arguments: map[string]any{"path": id}}}, Usage: usage}, nil
	}
	return domain.ModelResponse{Content: "全部檔案都已讀取完成。", Usage: usage}, nil
}

type inputRejection struct{ rejected bool }

func (e inputRejection) Error() string         { return "input is too long" }
func (e inputRejection) RequestRejected() bool { return e.rejected }

type evidenceRun struct {
	runner   *Runner
	server   *unreportedServer
	session  domain.Session
	executed int
	phases   map[any]int
}

func newEvidenceRun(server *unreportedServer) *evidenceRun {
	run := &evidenceRun{server: server, session: testSession(), phases: map[any]int{}}
	run.session.ProviderID, run.session.Model = "p", "m"
	sessions := newMemorySessions(run.session)
	run.runner = newTestRunner(sessions, &scriptedModel{}, &fakeTools{
		definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}},
		execute: func(_ context.Context, _ domain.Session, call domain.ToolCall) (domain.ToolExecution, error) {
			run.executed++
			return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: call.ID + strings.Repeat("檔案內容", 700)}, nil
		},
	})
	run.runner.Model, run.runner.Context.Model, run.runner.Context.Capabilities = server, server, server
	run.runner.Budget = domain.RunBudget{MaxTurns: 40}
	run.runner.SystemPrompt = strings.Repeat("固定指示", 1000)
	return run
}

func (r *evidenceRun) run(t *testing.T) error {
	t.Helper()
	_, err := r.runner.Run(context.Background(), Input{Session: r.session, UserInput: "讀取所有檔案"}, func(event domain.EngineEvent) error {
		message, _ := event.Payload["message"].(map[string]any)
		if metadata, _ := message["metadata"].(map[string]any); event.Type == "message.end" && metadata["internal"] == true {
			r.phases[metadata["phase"]]++
		}
		return nil
	})
	return err
}

func TestUnknownWindowGrowsWithAcceptedInput(t *testing.T) {
	run := newEvidenceRun(&unreportedServer{reads: 9})
	if err := run.run(t); err != nil {
		t.Fatal(err)
	}
	largest := run.server.sizes[len(run.server.sizes)-1]
	if run.executed != 9 || run.server.summaries != 0 || len(run.phases) != 0 || largest < 2*unknownWindowBudget {
		t.Fatalf("執行 %d 次，摘要 %d 次，作廢 %v，最長 %d", run.executed, run.server.summaries, run.phases, largest)
	}
}

// 沒有回報用量就沒有依據，仍使用後備預算。
func TestUnknownWindowNeedsReportedUsage(t *testing.T) {
	run := newEvidenceRun(&unreportedServer{})
	config := normalizeContextConfig(ContextConfig{})
	run.runner.Context.observeInput(run.session, inputProjection{expected: 30_000, beyondFallback: true}, 0, true)
	if got := run.runner.Context.provenBudget(run.session, 12_288, config); got != 12_288 {
		t.Fatalf("預算 = %d", got)
	}
	run.runner.Context.observeInput(run.session, inputProjection{}, 1_000_000, true)
	if got := run.runner.Context.provenBudget(run.session, 12_288, config); got != config.MaxEstimatedTokens {
		t.Fatalf("放寬後仍不可超過設定的上限：%d", got)
	}
}

// 上游拒絕時沒有說明容量：回到已接受過的長度，整理歷史後完成工作，之後不再嘗試。
func TestRejectedGrowthReturnsToProvenLength(t *testing.T) {
	run := newEvidenceRun(&unreportedServer{window: 19_000, reads: 12})
	for range 2 {
		if err := run.run(t); err != nil {
			t.Fatal(err)
		}
		run.server.reads = 6
	}
	if run.executed != 18 || run.server.overflows != 1 || run.phases["context_limit_retry"] != 1 || run.server.summaries == 0 {
		t.Fatalf("執行 %d 次，超過 %d 次，作廢 %v，摘要 %d 次", run.executed, run.server.overflows, run.phases, run.server.summaries)
	}
}

// 上游默默截掉開頭時，回覆不採用，其中的工具呼叫也不執行。
func TestTruncatedInputIsNotTrusted(t *testing.T) {
	for _, searched := range []bool{false, true} {
		run := newEvidenceRun(&unreportedServer{window: 19_000, truncate: true, reads: 12, searched: searched})
		if err := run.run(t); err != nil {
			t.Fatal(err)
		}
		discarded := run.phases["input_truncated"]
		if discarded != 1 || run.executed != 12-discarded || run.server.overflows > 2 {
			t.Fatalf("搜尋 %v：執行 %d 次，超過 %d 次，作廢 %v", searched, run.executed, run.server.overflows, run.phases)
		}
	}
}

// 認證或額度等錯誤與長度無關，整理歷史沒有幫助。
func TestUnrelatedRejectionIsReported(t *testing.T) {
	manager := &ContextManager{}
	projection := inputProjection{previous: 12_000, expected: 15_000, beyondFallback: true}
	for name, test := range map[string]struct {
		projection inputProjection
		err        error
		want       bool
	}{
		"內容被拒":     {projection, fmt.Errorf("請求失敗：%w", inputRejection{rejected: true}), true},
		"與內容無關":    {projection, inputRejection{}, false},
		"其他錯誤":     {projection, errors.New("connection reset"), false},
		"長度原本就放得下": {inputProjection{expected: 9_000}, inputRejection{rejected: true}, false},
	} {
		if got := manager.rejectInput(testSession(), test.projection, test.err); got != test.want {
			t.Errorf("%s：%v", name, got)
		}
	}
}

func TestTruncationNeedsComparableRequests(t *testing.T) {
	session := testSession()
	grown := inputProjection{previous: 12_000, expected: 15_000, beyondFallback: true}
	for name, test := range map[string]struct {
		projection inputProjection
		reported   int
		changed    bool
		want       bool
	}{
		"正常增加":      {projection: grown, reported: 14_800},
		"估算偏高":      {projection: grown, reported: 13_600},
		"大部分被截掉":    {projection: grown, reported: 13_400, want: true},
		"用量變少":      {projection: grown, reported: 11_000, want: true},
		"換了提示或工具":   {projection: grown, reported: 11_000, changed: true},
		"增量太小":      {projection: inputProjection{previous: 12_000, expected: 12_200, beyondFallback: true}, reported: 12_010},
		"用量完全不變":    {projection: inputProjection{previous: 12_000, expected: 12_060, beyondFallback: true}, reported: 12_000, want: true},
		"沒有上一次的用量":  {projection: inputProjection{expected: 15_000, beyondFallback: true}, reported: 9_000},
		"後備預算以內":    {projection: inputProjection{previous: 5_000, expected: 9_000}, reported: 5_000},
		"剛確認過的長度以內": {projection: inputProjection{previous: 12_000, expected: 15_000, beyondFallback: true, proven: true}, reported: 12_000},
	} {
		if got := (&ContextManager{}).observeInput(session, test.projection, test.reported, !test.changed); got != test.want {
			t.Errorf("%s：%v", name, got)
		}
	}
}

func TestProjectionFollowsMeasuredScale(t *testing.T) {
	manager, session := &ContextManager{}, testSession()
	for name, test := range map[string]struct{ estimated, reported, projected, want int }{
		"估算準確":  {13_000, 10_000, 13_000, 13_000},
		"實際較多":  {11_000, 12_000, 15_000, 12_000 + 4_500},
		"實際較少":  {23_000, 10_000, 13_000, 10_000 + 1_500},
		"比例有上限": {4_000, 12_000, 15_000, 12_000 + 6_000},
		"沒有實測":  {13_000, 0, 0, 13_000},
	} {
		if got := manager.projectInput(session, test.estimated, test.reported, test.projected, 12_288).expected; got != test.want {
			t.Errorf("%s：%d，預期 %d", name, got, test.want)
		}
	}
}

// 使用者可能以較小的視窗重新載入模型，先前接受過的長度就不再適用。
func TestSmallerWindowReplacesEarlierEvidence(t *testing.T) {
	manager, session := &ContextManager{}, testSession()
	config := normalizeContextConfig(ContextConfig{})
	manager.observeInput(session, inputProjection{}, 40_000, true)
	manager.capInput(session, inputProjection{previous: 14_000, expected: 18_000, beyondFallback: true})
	if got := manager.provenBudget(session, 12_288, config); got != 14_000 {
		t.Fatalf("預算 = %d", got)
	}
	if !manager.projectInput(session, 14_000, 0, 0, 12_288).proven || manager.projectInput(session, 14_001, 0, 0, 12_288).proven {
		t.Fatal("只有上限以內的長度不必再核對")
	}
	// 期限過後才重新嘗試更長的輸入。
	manager.evidence.update(session, func(value *acceptedInput) { value.cappedUntil = time.Now().Add(-time.Second) })
	if got := manager.provenBudget(session, 12_288, config); got != 28_000 {
		t.Fatalf("期限過後的預算 = %d", got)
	}
	other := session
	other.Model = "another"
	if got := manager.provenBudget(other, 12_288, config); got != 12_288 {
		t.Fatalf("其他模型沿用了紀錄：%d", got)
	}
}

// 重新啟動後從對話紀錄取回接受過的長度，第一個請求的提示才會與上次相同。
func TestAcceptedInputSurvivesRestart(t *testing.T) {
	first := newEvidenceRun(&unreportedServer{reads: 5})
	if err := first.run(t); err != nil {
		t.Fatal(err)
	}
	restart := func(session domain.Session) *ContextManager {
		manager := &ContextManager{Sessions: first.runner.Sessions, Capabilities: first.server}
		manager.withKnownLimit(context.Background(), session)
		return manager
	}
	accepted, _ := restart(first.session).evidence.load(first.session, time.Now())
	if last := first.server.sizes[len(first.server.sizes)-1]; accepted != last || restart(first.session).smallContext(context.Background(), first.session) {
		t.Fatalf("取回 %d，上次 %d", accepted, last)
	}
	changed := first.session
	changed.Model = "another"
	if accepted, _ := restart(changed).evidence.load(changed, time.Now()); accepted != 0 {
		t.Fatalf("更換模型後沿用了 %d", accepted)
	}
}

// 沒有歷史可以整理時，重送一次仍被拒絕就要回報原本的錯誤。
func TestOverlongInputIsRetriedOnce(t *testing.T) {
	run := newEvidenceRun(&unreportedServer{window: 1})
	run.runner.SystemPrompt = strings.Repeat("固定指示", 2700)
	if err := run.run(t); !errors.As(err, &inputRejection{}) || run.server.overflows != 2 || run.phases["context_limit_retry"] != 1 {
		t.Fatalf("err = %v，送出 %d 次，作廢 %v", err, run.server.overflows, run.phases)
	}
}

// Provider 宣告的視窗優先，實際接受過更長的輸入也不改變。
func TestDeclaredWindowIsNotGrown(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	manager := &ContextManager{Model: &scriptedModel{}, Sessions: newMemorySessions(session), Capabilities: fixedWindow(20_000)}
	before, err := manager.Build(context.Background(), session, "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	manager.observeInput(session, inputProjection{}, 100_000, true)
	after, err := manager.Build(context.Background(), session, "system", nil)
	if err != nil || after.Budget != before.Budget || after.projection != (inputProjection{}) {
		t.Fatalf("預算 %d → %d，err = %v", before.Budget, after.Budget, err)
	}
}

// 放寬之後，摘要仍要接在原有的對話之後送出，才能重用已快取的開頭。
func TestSummaryAfterGrowthReusesPrefix(t *testing.T) {
	run := newEvidenceRun(&unreportedServer{reads: 12})
	run.runner.Context.Config.MaxHistoryCharacters = 22_000
	if err := run.run(t); err != nil {
		t.Fatal(err)
	}
	if run.server.summaries == 0 || run.server.separateSummaries != 0 {
		t.Fatalf("摘要 %d 次，其中 %d 次另外送出", run.server.summaries, run.server.separateSummaries)
	}
}
