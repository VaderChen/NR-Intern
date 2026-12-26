package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// answeredRuns 依序加入 count 次已回答的工作，每次讀取一個約 size 字的檔案。
func answeredRuns(t *testing.T, sessions *memorySessions, from, count, size int) {
	t.Helper()
	for index := from; index < from+count; index++ {
		appendTestMessage(t, sessions, domain.Message{ID: fmt.Sprintf("u%d", index), Role: "user", Content: fmt.Sprintf("要求 %d", index)})
		appendTestMessage(t, sessions, assistantWithCalls(fmt.Sprintf("a%d", index), domain.ToolCall{ID: fmt.Sprintf("c%d", index), Name: "file_read", Arguments: map[string]any{"path": fmt.Sprintf("f%d.txt", index)}}))
		result := toolResult(fmt.Sprintf("r%d", index), fmt.Sprintf("c%d", index), strings.Repeat(fmt.Sprintf("第%d份資料 ", index), size/7))
		result.ToolName = "file_read"
		appendTestMessage(t, sessions, result)
		appendTestMessage(t, sessions, domain.Message{ID: fmt.Sprintf("f%d", index), Role: "assistant", Content: fmt.Sprintf("回答 %d", index)})
	}
}

func clearedIDs(messages []domain.Message) string {
	ids := []string{}
	for _, message := range messages {
		if strings.Contains(message.Content, "[已移出") {
			ids = append(ids, message.ID)
		}
	}
	return strings.Join(ids, ",")
}

func boundaries(messages []domain.Message) []string {
	ids := []string{}
	for _, message := range messages {
		if message.CacheBoundary {
			ids = append(ids, message.ID)
		}
	}
	return ids
}

// 已回答過的舊結果足以騰出空間時不產生摘要；要求、回答、呼叫參數與最近一次的結果都原樣保留。
// 之後的每一步、不沿用記憶體的重新載入，都要得到逐字相同的歷史。
func TestOlderResultsAreClearedBeforeSummarizing(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	model := &scriptedModel{}
	manager := &ContextManager{Model: model, Sessions: sessions, Config: ContextConfig{MaxHistoryCharacters: 24_000}}
	answeredRuns(t, sessions, 0, 8, 4_000)
	appendTestMessage(t, sessions, domain.Message{ID: "now", Role: "user", Content: "目前的要求"})
	ctx := withRunTranscript(context.Background())
	window, err := manager.Build(ctx, session, "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := clearedIDs(window.Messages); window.ClearedResults != 7 || got != "r0,r1,r2,r3,r4,r5,r6" || window.Compacted || len(model.requests) != 0 || window.Summary != "" {
		t.Fatalf("清理 %d 則（%s），摘要請求 %d 次", window.ClearedResults, got, len(model.requests))
	}
	if len(window.Messages) != 33 || window.Messages[0].Content != "要求 0" || window.Messages[3].Content != "回答 0" || window.Messages[1].ToolCalls[0].Arguments["path"] != "f0.txt" {
		t.Errorf("其他內容應原樣保留：%+v", window.Messages[:4])
	}
	if first, next := window.Messages[2].Content, window.Messages[6].Content; first != clearedResultRules+`[已移出：tool_result_read {"result_id":"r0"}]` || next != `[已移出：tool_result_read {"result_id":"r1"}]` {
		t.Errorf("規則只寫在第一則：%s\n%s", first, next)
	}
	// 第 8 次工作（索引 28 起）的結果沒有移出，它的要求是下一次清理仍不會改動的位置。
	if got := boundaries(window.Messages); !slices.Equal(got, []string{"u7"}) {
		t.Errorf("快取點：%v", got)
	}
	entry, err := sessions.LatestEntryOfType(ctx, session.ID, domain.SessionEntryToolResultsCleared)
	if err != nil || !domain.HistoryEntryType(entry.Type) {
		t.Fatalf("%+v %v", entry, err)
	}
	for name, next := range map[string]context.Context{"同一個 Run": ctx, "重新載入": context.Background()} {
		again, err := manager.Build(next, session, "system", nil)
		if err != nil || again.ClearedResults != 0 || !reflect.DeepEqual(again.Messages, window.Messages) {
			t.Errorf("%s 的歷史應相同且不再清理：%d %v", name, again.ClearedResults, err)
		}
	}
	// 繼續工作後再次清理；已經換掉的內容不變。
	answeredRuns(t, sessions, 8, 7, 4_000)
	appendTestMessage(t, sessions, domain.Message{ID: "later", Role: "user", Content: "後來的要求"})
	later, err := manager.Build(ctx, session, "system", nil)
	if err != nil || later.ClearedResults != 7 || len(model.requests) != 0 || !reflect.DeepEqual(later.Messages[:28], window.Messages[:28]) {
		t.Errorf("第二次清理 %d 則，摘要請求 %d 次：%v", later.ClearedResults, len(model.requests), err)
	}
	if got := boundaries(later.Messages); !slices.Equal(got, []string{"u7", "u14"}) {
		t.Errorf("前一個快取點必須保留在原位：%v", got)
	}
	// 紀錄包含先前移出的，下一次載入才能一併略過正文。
	entry, err = sessions.LatestEntryOfType(ctx, session.ID, domain.SessionEntryToolResultsCleared)
	if err != nil || len(clearedSequences(entry)) != 14 {
		t.Errorf("第二次紀錄列出 %d 則：%v", len(clearedSequences(entry)), err)
	}
	if again, err := manager.Build(context.Background(), session, "system", nil); err != nil || again.ClearedResults != 0 || !reflect.DeepEqual(again.Messages, later.Messages) {
		t.Errorf("兩次清理後重新載入的歷史應相同：%d %v", again.ClearedResults, err)
	}
}

func TestAnsweredThroughKeepsTheLatestAnsweredWork(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	answeredRuns(t, sessions, 0, 3, 700)
	appendTestMessage(t, sessions, domain.Message{ID: "now", Role: "user", Content: "追問"})
	messages, err := (&ContextManager{Sessions: sessions}).historyMessages(context.Background(), session.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	through := answeredThrough(messages)
	if index := slices.IndexFunc(messages, func(item sequencedMessage) bool { return item.Sequence == through }); index < 0 || messages[index].Message.ID != "f1" {
		t.Errorf("應到第二次工作的回答為止，得到序號 %d", through)
	}
}

// 移出結果後空間仍然不夠時直接產生摘要：否則很快又要改寫一次歷史，快取反而更常失效。
func TestSmallGainIsSummarizedInstead(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	answeredRuns(t, sessions, 0, 2, 4_000)
	for index := range 6 { // 大部分是無法移出的回答。
		appendTestMessage(t, sessions, domain.Message{ID: fmt.Sprint("q", index), Role: "user", Content: "請詳細說明"})
		appendTestMessage(t, sessions, domain.Message{ID: fmt.Sprint("long", index), Role: "assistant", Content: strings.Repeat("詳細說明", 1_000)})
	}
	appendTestMessage(t, sessions, domain.Message{ID: "now", Role: "user", Content: "繼續"})
	model := &scriptedModel{responses: []domain.ModelResponse{{Content: "摘要"}}}
	window, err := (&ContextManager{Model: model, Sessions: sessions, Config: ContextConfig{MaxHistoryCharacters: 30_000}}).Build(context.Background(), session, "system", nil)
	if err != nil || !window.Compacted || window.ClearedResults != 0 {
		t.Errorf("壓縮 %t，清理 %d 則：%v", window.Compacted, window.ClearedResults, err)
	}
	if _, err := sessions.LatestEntryOfType(context.Background(), session.ID, domain.SessionEntryToolResultsCleared); err == nil {
		t.Error("沒有採用時不應留下清理紀錄")
	}
}

// 進行中的工作可能需要同時比較多份資料，移除後模型只會反覆重讀；仍然使用摘要。
func TestUnfinishedWorkIsSummarizedInstead(t *testing.T) {
	for name, prepare := range map[string]func(*memorySessions){
		"同一次工作": func(sessions *memorySessions) {
			appendTestMessage(t, sessions, domain.Message{ID: "now", Role: "user", Content: "比較所有檔案"})
			for index := range 9 {
				appendTestMessage(t, sessions, assistantWithCalls(fmt.Sprint("a", index), domain.ToolCall{ID: fmt.Sprint("c", index), Name: "file_read"}))
				appendTestMessage(t, sessions, toolResult(fmt.Sprint("r", index), fmt.Sprint("c", index), strings.Repeat("資料", 2_000)))
			}
		},
		"沒有回答就中斷": func(sessions *memorySessions) {
			for index := range 9 {
				appendTestMessage(t, sessions, domain.Message{ID: fmt.Sprint("u", index), Role: "user", Content: "繼續"})
				appendTestMessage(t, sessions, assistantWithCalls(fmt.Sprint("a", index), domain.ToolCall{ID: fmt.Sprint("c", index), Name: "file_read"}))
				appendTestMessage(t, sessions, toolResult(fmt.Sprint("r", index), fmt.Sprint("c", index), strings.Repeat("資料", 2_000)))
				appendTestMessage(t, sessions, domain.Message{ID: fmt.Sprint("i", index), Role: "assistant", Content: "截斷", Metadata: map[string]any{"internal": true, "phase": "output_truncated"}})
			}
			appendTestMessage(t, sessions, domain.Message{ID: "now", Role: "user", Content: "繼續"})
		},
	} {
		session := testSession()
		sessions := newMemorySessions(session)
		prepare(sessions)
		model := &scriptedModel{responses: []domain.ModelResponse{{Content: "摘要"}}}
		window, err := (&ContextManager{Model: model, Sessions: sessions, Config: ContextConfig{MaxHistoryCharacters: 30_000}}).Build(context.Background(), session, "system", nil)
		if err != nil || !window.Compacted || window.ClearedResults != 0 || len(model.requests) != 1 {
			t.Errorf("%s：壓縮 %t，清理 %d 則，摘要請求 %d 次，%v", name, window.Compacted, window.ClearedResults, len(model.requests), err)
		}
	}
}

func TestClearedResultKeepsWhatLaterWorkNeeds(t *testing.T) {
	long := strings.Repeat("內容", 400)
	message := func(name, content string) domain.Message {
		value := toolResult("id-"+name, "call", content)
		value.ToolName = name
		return value
	}
	for _, name := range []string{"plan_get", "plan_create", "ask_user", findToolsToolName} {
		if clearableResult(message(name, long)) {
			t.Errorf("%s 的結果應保留", name)
		}
	}
	if clearableResult(message("file_read", "很短")) || clearableResult(domain.Message{ID: "u", Role: "user", Content: long}) || clearableResult(domain.Message{Role: "tool", Content: long}) {
		t.Error("短結果、使用者訊息與無法再讀取的結果應保留")
	}
	paged := message(domain.ToolResultReadName, long)
	paged.Metadata = map[string]any{"source_result_id": "original", "offset": float64(9_000)}
	if stub := clearedResult(paged, false).Content; !strings.Contains(stub, `{"result_id":"original","offset":9000}`) {
		t.Errorf("續讀的結果應指回原本的位置：%s", stub)
	}
	failed := message("shell_exec", long)
	failed.IsError, failed.Images = true, []domain.ImageRef{{}}
	if got := clearedResult(failed, false); !got.IsError || got.Images != nil || !strings.Contains(got.Content, "沒有成功") || !strings.Contains(got.Content, "圖片") || !clearableResult(failed) {
		t.Errorf("%+v", got)
	}
}

// 清理之前實測的用量不再適用；沿用它會在下一步再觸發一次壓縮。
func TestUsageBeforeClearingIsNotReused(t *testing.T) {
	session := testSession()
	session.ProviderID, session.Model = "p", "m"
	sessions := newMemorySessions(session)
	answeredRuns(t, sessions, 0, 8, 4_000)
	appendTestMessage(t, sessions, domain.Message{ID: "now", Role: "user", Content: "目前的要求"})
	measured := assistantWithCalls("measured", domain.ToolCall{ID: "last", Name: "file_read"})
	measured.ProviderID, measured.Model, measured.Usage = "p", "m", &domain.Usage{InputTokens: 33_000}
	appendTestMessage(t, sessions, measured)
	appendTestMessage(t, sessions, toolResult("last", "last", "ok"))
	model := &scriptedModel{responses: []domain.ModelResponse{{Content: "摘要"}}}
	manager := &ContextManager{Model: model, Sessions: sessions, Config: ContextConfig{MaxEstimatedTokens: 34_000, ReservedOutputTokens: 1}}
	ctx := withRunTranscript(context.Background())
	first, err := manager.Build(ctx, session, "system", nil)
	if err != nil || first.ClearedResults == 0 {
		t.Fatalf("%+v %v", first.ClearedResults, err)
	}
	for name, next := range map[string]context.Context{"同一個 Run": ctx, "重新載入": context.Background()} {
		if again, err := manager.Build(next, session, "system", nil); err != nil || again.ClearedResults != 0 || again.Compacted || len(model.requests) != 0 {
			t.Errorf("%s：再次清理 %d 則，摘要請求 %d 次，%v", name, again.ClearedResults, len(model.requests), err)
		}
	}
}

// 技能說明的做法之後仍要遵守，不論當時是直接讀檔或以命令讀取。
func TestSkillContentIsNotCleared(t *testing.T) {
	long := strings.Repeat("步驟", 400)
	var messages []sequencedMessage
	add := func(message domain.Message) {
		messages = append(messages, sequencedMessage{Sequence: int64(len(messages) + 1), Message: message})
	}
	for index, arguments := range []map[string]any{
		{"path": ".agents/skills/release/SKILL.md"}, {"command": "cat .claude/skills/deploy/SKILL.md"}, {"path": "docs/release.md", "offset": 3},
	} {
		id := fmt.Sprint("c", index)
		add(assistantWithCalls("a"+id, domain.ToolCall{ID: id, Name: "file_read", Arguments: arguments}))
		add(toolResult("r"+id, id, long))
	}
	sequences, cleared := resultsToClear(messages, 100)
	clearResults(messages, sequences, 100)
	if cleared != 1 || messages[1].Message.Content != long || messages[3].Message.Content != long || messages[5].Message.Content == long {
		t.Fatalf("應只移出一般檔案的內容，移出 %d 則", cleared)
	}
}

// 重新載入時依紀錄的清單移出，不重新判斷：判斷規則改變後，先前送出的歷史仍須相同。
func TestClearedResultsFollowTheRecord(t *testing.T) {
	session := testSession()
	sessions := newMemorySessions(session)
	answeredRuns(t, sessions, 0, 3, 4_000)
	appendTestMessage(t, sessions, toolResult("short", "none", "很短"))
	manager := &ContextManager{Sessions: sessions}
	entries, _ := sessions.ListEntries(context.Background(), session.ID)
	sequence := map[string]int64{}
	for _, entry := range entries {
		sequence[entry.Message.ID] = entry.Sequence
	}
	load := func(after int64) []domain.Message {
		messages, err := manager.historyMessages(context.Background(), session.ID, after)
		if err != nil {
			t.Fatal(err)
		}
		return sequencedToMessages(messages)
	}
	if err := manager.recordClearedResults(context.Background(), session.ID, sequence["short"], []int64{sequence["r1"], sequence["short"]}, 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	messages := load(0)
	if got := clearedIDs(messages); got != "r1,short" || len(messages[2].Content) < 4_000 {
		t.Errorf("移出 %s，第一份結果剩 %d 字", got, len(messages[2].Content))
	}
	// 紀錄早於讀取起點時不再套用，也不可略過正文。
	entry, err := sessions.LatestEntryOfType(context.Background(), session.ID, domain.SessionEntryToolResultsCleared)
	if err != nil {
		t.Fatal(err)
	}
	if ctx, err := manager.withoutClearedContent(context.Background(), session.ID, entry.Sequence); err != nil || ports.OmittedContent(ctx) != nil {
		t.Errorf("不會套用的紀錄不應略過正文：%v", err)
	}
	if ctx, err := manager.withoutClearedContent(context.Background(), session.ID, entry.Sequence-1); err != nil || len(ports.OmittedContent(ctx)) != 2 {
		t.Errorf("應略過兩則正文：%v", err)
	}
}
