package harness

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// 重新啟動後的第一個請求必須完整沿用上一次請求的開頭，包括註記與工具目錄；沒有保存的狀態時則會改寫。
// 第一個程式沒有任何關閉的步驟，與當機或被強制結束相同。
func TestConversationSurvivesRestartSmoke(t *testing.T) {
	for _, protocol := range []string{"chat", "claude", "responses"} {
		for _, restore := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/restore=%v", protocol, restore), func(t *testing.T) {
				server := newPromptCacheServer(t, protocol, func(request int) (string, string) {
					if request%3 == 0 {
						return "", ""
					}
					return "file_read", fmt.Sprintf(`{"path":"file-%d.txt"}`, request)
				})
				first, session := promptCacheRunner(t, server)
				first.MaxAutonomousToolTurns = 90
				tools := first.Tools.(*fakeTools)
				tools.definitions = append(tools.definitions, catalogTools()...)
				ask := func(runner *Runner, run int, question string) {
					t.Helper()
					if _, err := runner.Run(context.Background(), Input{RunID: fmt.Sprintf("run_%d", run), Session: session, UserInput: question}, nil); err != nil {
						t.Fatal(err)
					}
				}
				ask(first, 0, "查詢製令目前狀態")
				ask(first, 1, "部門人員統計")
				before, _ := promptSegments(t, server.bodies[len(server.bodies)-1])
				second, _ := promptCacheRunner(t, server)
				second.MaxAutonomousToolTurns, second.Tools = 90, tools
				second.Sessions, second.Context.Sessions = first.Sessions, first.Sessions
				// 續接狀態的簽章金鑰由程式跨重啟保存（continuationKeyFilename），這裡以同一個轉接器代表。
				second.Model, second.Context.Model = first.Model, first.Model
				if !restore {
					first.Sessions.(*memorySessions).promptState = nil
				}
				count := len(server.bodies)
				ask(second, 2, "繼續")
				after, _ := promptSegments(t, server.bodies[count])
				if restore {
					assertExtends(t, "重新啟動後的請求", before, after)
					return
				}
				for index := range before {
					if index >= len(after) || before[index] != after[index] {
						return
					}
				}
				t.Fatal("沒有還原狀態卻完全沿用，測試沒有涵蓋註記與目錄")
			})
		}
	}
}

// 隔離專案的內容不能寫到磁碟；尚未送出的註記不在上一次請求裡，也不保存。
func TestConversationStateSkipsUnsafeContent(t *testing.T) {
	conversation := func(text string) runConversation {
		return runConversation{notes: &runNotes{entries: []harnessNote{{kind: notePlan, text: text}, {kind: noteDirective, text: "尚未送出", pending: true}}}}
	}
	save := func(value runConversation) string {
		sessions := newMemorySessions(testSession())
		(&Runner{Sessions: sessions}).saveConversation(t.Context(), testSession().ID, value, nil)
		return string(sessions.promptState)
	}
	isolated := conversation("隔離內容")
	isolated.volatile = true
	if data := save(isolated); data != "" {
		t.Errorf("保存了隔離專案的對話：%s", data)
	}
	if data := save(runConversation{}); data != "" {
		t.Errorf("沒有註記仍保存：%s", data)
	}
	if data := save(conversation(strings.Repeat("長", maxConversationState))); data != "" {
		t.Error("超過大小上限仍保存")
	}
	if data := save(conversation("目前計畫")); !strings.Contains(data, "目前計畫") || strings.Contains(data, "尚未送出") {
		t.Errorf("保存的內容錯誤：%s", data)
	}
}

// 隔離專案的 Run 結束後，儲存層不能收到任何內容。
func TestIsolatedRunsNeverSaveTheirState(t *testing.T) {
	session := testSession()
	session.Metadata = map[string]any{"ephemeral_project": true}
	if !ephemeralProjectSession(session) {
		t.Fatal("隔離專案的判斷方式已改變")
	}
	sessions := newMemorySessions(session)
	runner := newTestRunner(sessions, &scriptedModel{responses: []domain.ModelResponse{{Content: "完成。"}}}, &fakeTools{})
	if _, err := runner.Run(t.Context(), Input{RunID: "run_1", Session: session, UserInput: "你好"}, nil); err != nil {
		t.Fatal(err)
	}
	if sessions.promptState != nil {
		t.Errorf("保存了 %s", sessions.promptState)
	}
}

// 無效、過期、時間錯誤或屬於其他對話的狀態一律忽略，不能讓 Run 失敗。
func TestConversationStateIsIgnoredWhenUnusable(t *testing.T) {
	session := testSession()
	saved := func(edit func(*conversationState)) []byte {
		state := conversationState{Version: conversationStateVersion, SessionID: session.ID, UsedAt: time.Now(), Provider: "p", Model: "m", Notes: []conversationNote{{Kind: notePlan, Text: "計畫"}}, HasCatalog: true, Tools: []string{"a"}}
		edit(&state)
		data, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	age := func(value time.Duration) []byte {
		return saved(func(state *conversationState) { state.UsedAt = time.Now().Add(-value) })
	}
	for name, test := range map[string]struct {
		data        []byte
		local, want bool
	}{
		"目前的狀態":  {data: age(time.Minute), want: true},
		"沒有紀錄":   {},
		"空檔案":    {data: []byte{}},
		"寫到一半":   {data: age(0)[:40]},
		"其他版本":   {data: saved(func(state *conversationState) { state.Version = 99 })},
		"其他對話":   {data: saved(func(state *conversationState) { state.SessionID = "other" })},
		"時間在未來":  {data: age(-time.Hour)},
		"雲端已過期":  {data: age(sessionMemoryLifetime + time.Minute)},
		"本機仍可沿用": {data: age(sessionMemoryLifetime + time.Minute), local: true, want: true},
		"本機也已過期": {data: age(localPromptLifetime + time.Minute), local: true},
	} {
		sessions := newMemorySessions(session)
		sessions.promptState = test.data
		runner := newTestRunner(sessions, &scriptedModel{}, &fakeTools{})
		runner.Context.Capabilities = &fakeCapabilities{capabilities: domain.ModelCapabilities{ReusesPrefix: test.local}}
		runner.recallConversation(t.Context(), session.ID)
		value, known := runner.conversations.load(session.ID, time.Now())
		catalog, hasCatalog := runner.catalogs.load(session.ID, time.Now())
		if known != test.want || hasCatalog != test.want || known && (len(value.notes.entries) != 1 || len(catalog.names) != 1) {
			t.Errorf("%s：沿用 %v、目錄 %v，應為 %v", name, known, hasCatalog, test.want)
		}
	}
	// 記憶體裡的狀態比保存的新，不能被取代。
	sessions := newMemorySessions(session)
	sessions.promptState = age(time.Minute)
	runner := newTestRunner(sessions, &scriptedModel{}, &fakeTools{})
	runner.conversations.store(session.ID, runConversation{notes: &runNotes{run: 7}}, time.Now())
	runner.recallConversation(t.Context(), session.ID)
	if value, _ := runner.conversations.load(session.ID, time.Now()); value.notes.run != 7 {
		t.Error("以舊的紀錄取代了記憶體裡的狀態")
	}
}

// 長工作進行中也要定期保存，否則中途被強制結束時，整個 Run 的內容都要重新計算；間隔內不重複寫入。
func TestLongRunsSaveTheirStateAsTheyGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		session := testSession()
		sessions := newMemorySessions(session)
		saves := 0
		sessions.onPromptState = func() { saves++ }
		model := &scriptedModel{}
		waits := []time.Duration{time.Second, conversationSaveInterval, time.Second, time.Second, conversationSaveInterval + time.Second}
		for index := range waits {
			model.responses = append(model.responses, domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: fmt.Sprintf("call_%d", index), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprint(index)}}}})
		}
		model.responses = append(model.responses, domain.ModelResponse{Content: "完成。"})
		step, during := 0, []int{}
		tools := &fakeTools{
			definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}},
			execute: func(context.Context, domain.Session, domain.ToolCall) (domain.ToolExecution, error) {
				during = append(during, saves)
				time.Sleep(waits[step])
				step++
				return domain.ToolExecution{Content: "內容"}, nil
			},
		}
		runner := newTestRunner(sessions, model, tools)
		runner.Budget.MaxTurns, runner.MaxAutonomousToolTurns = 96, 90
		if _, err := runner.Run(t.Context(), Input{RunID: "run_1", Session: session, UserInput: "讀取檔案"}, nil); err != nil {
			t.Fatal(err)
		}
		if want := []int{0, 0, 1, 1, 1}; !slices.Equal(during, want) || saves != 3 {
			t.Errorf("各步驟之前已保存 %v 次，應為 %v；合計 %d 次，應為 3", during, want, saves)
		}
	})
}

func TestStalledCallsCountOnlyIdenticalQuickFailures(t *testing.T) {
	call := domain.ToolCall{Name: "file_read", Arguments: map[string]any{"path": "missing"}}
	failed, succeeded := domain.ToolExecution{IsError: true, Content: "找不到檔案"}, domain.ToolExecution{Content: "ok"}
	var stalled stalledCalls
	for range stalledCallLimit * 2 {
		stalled.observe(call, failed, 2*stalledCallWait)
	}
	for index := range stalledCallLimit * 2 {
		stalled.observe(domain.ToolCall{Name: "file_read", Arguments: map[string]any{"path": index}}, failed, 0)
	}
	for range 3 {
		for range stalledCallLimit - 1 {
			stalled.observe(call, failed, 0)
		}
		stalled.observe(call, succeeded, 0)
	}
	if reason := stalled.reason(); reason != "" {
		t.Fatalf("等待、不同參數或之後成功的呼叫不應觸發：%s", reason)
	}
	notices := 0
	for range stalledCallLimit {
		if stalled.observe(call, failed, 0) != "" {
			notices++
		}
		// 夾雜其他失敗仍是原地打轉。
		stalled.observe(domain.ToolCall{Name: "other"}, domain.ToolExecution{IsError: true, Content: fmt.Sprint(notices)}, 2*stalledCallWait)
	}
	if notices != 1 || !strings.Contains(stalled.reason(), "file_read") {
		t.Fatalf("提醒 %d 次，停止原因 %q", notices, stalled.reason())
	}
}

// 不存在的工具、唯讀工具與目錄檢索反覆失敗時，必須提前收尾並給出回答，而不是用完回合上限。
func TestRunStopsRepeatingTheSameFailure(t *testing.T) {
	for _, name := range []string{"missing_tool", "file_read"} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{}
			for range stalledCallLimit {
				model.responses = append(model.responses, domain.ModelResponse{ToolCalls: []domain.ToolCall{{ID: fmt.Sprintf("call_%d", len(model.responses)), Name: name, Arguments: map[string]any{"path": "a"}}}})
			}
			model.responses = append(model.responses, domain.ModelResponse{Content: "無法讀取檔案，已說明原因。"})
			tools := &fakeTools{
				definitions: []domain.ToolDefinition{{Name: "file_read", ReadOnly: true}},
				execute: func(context.Context, domain.Session, domain.ToolCall) (domain.ToolExecution, error) {
					return domain.ToolExecution{}, errors.New("找不到檔案")
				},
			}
			runner := newTestRunner(newMemorySessions(testSession()), model, tools)
			runner.Budget.MaxTurns, runner.MaxAutonomousToolTurns = 96, 90
			result, err := runner.Run(context.Background(), Input{RunID: "run_stalled", Session: testSession(), UserInput: "讀取檔案"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(model.requests) != stalledCallLimit+1 || len(model.lastRequest().Tools) != 0 || !strings.Contains(result.Message.Content, "無法讀取檔案") {
				t.Fatalf("請求 %d 次，最後公開 %d 個工具，回答 %q", len(model.requests), len(model.lastRequest().Tools), result.Message.Content)
			}
			reminded := 0
			for _, message := range model.requests[stalledCallNotice].History {
				reminded += strings.Count(message.Content, "再試一次結果也不會改變")
			}
			if reminded != 1 {
				t.Fatalf("第 %d 次失敗後提醒 %d 次", stalledCallNotice, reminded)
			}
		})
	}
}
