package harness

import (
	"AgenticService/src/domain"
	"strings"
	"testing"
)

func noteHistory(ids ...string) []domain.Message {
	history := make([]domain.Message, 0, len(ids))
	for _, id := range ids {
		history = append(history, domain.Message{ID: id, Role: "assistant", Content: id})
	}
	return history
}

// noteLayout 以訊息內容描述順序；註記只留下本文。
func noteLayout(messages []domain.Message) string {
	parts := make([]string, 0, len(messages))
	header := harnessNoteHeader
	for _, message := range messages {
		text := message.Content
		if message.Metadata["phase"] == domain.MessagePhaseHarnessNote {
			// 只有第一則帶完整說明。
			text = strings.TrimSuffix(strings.TrimPrefix(text, "<harness_note>\n"+header+"\n\n"), "\n</harness_note>")
			header = harnessNoteShortHeader
			text = "[" + strings.ReplaceAll(text, "\n\n", "+") + "]"
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " ")
}

func assertNoteLayout(t *testing.T, notes *runNotes, want string, ids ...string) {
	t.Helper()
	if got := noteLayout(notes.weave(noteHistory(ids...))); got != want {
		t.Fatalf("排列 = %q，預期 %q", got, want)
	}
}

func TestRunNotesOnlyAppend(t *testing.T) {
	notes := &runNotes{leftovers: 100}
	notes.setState(noteRecall, "回憶", "")
	notes.setState(notePlan, "計畫一", "計畫取消")
	notes.prepare()
	assertNoteLayout(t, notes, "a [回憶+計畫一]", "a")

	// 內容沒變就不追加，原有位置也不動。
	notes.setState(noteRecall, "回憶", "")
	notes.setState(notePlan, "計畫一", "計畫取消")
	notes.prepare()
	assertNoteLayout(t, notes, "a [回憶+計畫一] user b", "a", "user", "b")

	notes.setState(notePlan, "計畫二", "計畫取消")
	notes.addEvent(noteDirective, "追問")
	notes.prepare()
	assertNoteLayout(t, notes, "a [回憶+計畫一] user b [計畫二+追問]", "a", "user", "b")

	// 同樣的追問在下一輪是新的事件，必須再送一次；已送出的保留在原位。
	notes.addEvent(noteDirective, "追問")
	notes.setState(notePlan, "", "計畫取消")
	notes.prepare()
	assertNoteLayout(t, notes, "a [回憶+計畫一] user b [計畫二+追問] c [追問+計畫取消]", "a", "user", "b", "c")
}

func TestRunNotesStartBeforeFirstMessage(t *testing.T) {
	notes := &runNotes{leftovers: 100}
	notes.setState(noteRecall, "回憶", "")
	notes.prepare()
	assertNoteLayout(t, notes, "[回憶]")
	notes.prepare()
	assertNoteLayout(t, notes, "[回憶] user a", "user", "a")
}

// 壓縮會移除註記依附的訊息；仍有效的狀態必須留下，過期內容則一併清除。
func TestRunNotesSurviveCompaction(t *testing.T) {
	notes := &runNotes{leftovers: 100}
	notes.setState(noteRecall, "回憶", "")
	notes.setState(notePlan, "計畫一", "")
	notes.prepare()
	assertNoteLayout(t, notes, "a [回憶+計畫一]", "a")
	notes.setState(notePlan, "計畫二", "")
	notes.addEvent(noteDirective, "舊追問")
	notes.prepare()
	assertNoteLayout(t, notes, "a [回憶+計畫一] b [計畫二+舊追問]", "a", "b")
	notes.addEvent(noteDirective, "新追問")
	notes.prepare()
	assertNoteLayout(t, notes, "[回憶] b [計畫二] c [新追問]", "b", "c")
}

func TestRunNotesBoundLeftovers(t *testing.T) {
	notes := &runNotes{leftovers: 4}
	for _, step := range []struct{ state, id, want string }{
		{"狀態1", "a", "a [狀態1]"},
		{"狀態2", "b", "a [狀態1] b [狀態2]"},
		{"狀態3", "c", "a b c [狀態3]"},
	} {
		notes.setState(notePlan, step.state, "")
		text := notes.prepare()
		if !strings.Contains(text, step.state) {
			t.Fatalf("預算未計入註記：%q", text)
		}
		ids := strings.Split("a b c", " ")[:strings.Index("abc", step.id)+1]
		assertNoteLayout(t, notes, step.want, ids...)
	}
}

// 小視窗不保留過期內容；請求失敗重跑時，同一輪的指示仍須送出且只有一份。
func TestRunNotesRetryKeepsDirective(t *testing.T) {
	notes := &runNotes{}
	notes.addEvent(noteDirective, "修正格式")
	notes.prepare()
	assertNoteLayout(t, notes, "a [修正格式]", "a")
	notes.retryTurn()
	notes.prepare()
	assertNoteLayout(t, notes, "a [修正格式]", "a")
	notes.prepare()
	assertNoteLayout(t, notes, "a b", "a", "b")
}

// 補上的中斷結果每次重讀都有新的訊息 ID，註記位置必須以工具呼叫辨識。
func TestRunNotesAnchorToToolCall(t *testing.T) {
	notes := &runNotes{leftovers: 100}
	notes.setState(notePlan, "計畫", "")
	notes.prepare()
	first := []domain.Message{{ID: "msg_1", Role: "tool", ToolCallID: "call", Content: "結果"}}
	if got := noteLayout(notes.weave(first)); got != "結果 [計畫]" {
		t.Fatal(got)
	}
	notes.prepare()
	second := []domain.Message{{ID: "msg_2", Role: "tool", ToolCallID: "call", Content: "結果"}, {ID: "b", Content: "b"}}
	if got := noteLayout(notes.weave(second)); got != "結果 [計畫] b" {
		t.Fatal(got)
	}
}

// 有些上游每一輪都重複使用相同的呼叫 ID；註記必須留在原來那一批結果之後。
func TestRunNotesKeepPlaceWhenCallIDsRepeat(t *testing.T) {
	call := func(assistant string, ids ...string) []domain.Message {
		messages := []domain.Message{{ID: assistant, Role: "assistant", Content: assistant}}
		for _, id := range ids {
			messages = append(messages, domain.Message{ID: assistant + id, Role: "tool", ToolCallID: id, Content: id})
		}
		return messages
	}
	notes := &runNotes{leftovers: 100}
	notes.setState(notePlan, "計畫", "")
	notes.prepare()
	history := call("a", "f:0")
	if got := noteLayout(notes.weave(history)); got != "a f:0 [計畫]" {
		t.Fatalf("第一輪 = %q", got)
	}
	notes.prepare()
	if got := noteLayout(notes.weave(append(history, call("b", "f:0", "f:1")...))); got != "a f:0 [計畫] b f:0 f:1" {
		t.Fatalf("第二輪 = %q", got)
	}
}
