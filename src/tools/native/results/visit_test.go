package results

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"strings"
	"testing"
)

// visitingMessages 另外具備逐筆走訪能力，並記錄走訪了幾則。
type visitingMessages struct {
	fakeMessages
	visited int
}

func (v *visitingMessages) VisitMessages(_ context.Context, id, containing string, visit func(domain.Message) error) error {
	for _, message := range v.sessions[id] {
		if !strings.Contains(message.ID+message.ToolCallID+message.Content, containing) {
			continue
		}
		v.visited++
		if err := visit(message); err != nil {
			return err
		}
	}
	return nil
}

func (v *visitingMessages) VisitEntries(context.Context, string, func(domain.SessionEntry) error) error {
	return nil
}

// 逐筆走訪與載入整段對話必須找到同一則結果，但不得再載入整段對話。
func TestOlderResultsAreFoundWithoutLoadingTheTranscript(t *testing.T) {
	var messages []domain.Message
	for index := range 400 {
		// 呼叫識別碼會重複，且內容可能提到其他識別碼。
		messages = append(messages, toolMessage(fmt.Sprintf("msg_%d", index), fmt.Sprintf("call_%d", index%7), fmt.Sprintf("內容 %d，參考 msg_%d", index, index+1)))
	}
	// 與某個呼叫識別碼同名的訊息識別碼必須優先。
	messages[20].ID = "call_3"
	sessions := map[string][]domain.Message{"s1": messages}
	for _, id := range []string{"msg_5", "msg_250", "msg_399", "call_2", "call_3", "msg_missing"} {
		full, visiting := &fakeMessages{sessions: sessions}, &visitingMessages{fakeMessages: fakeMessages{sessions: sessions}}
		want := read(t, full, map[string]any{"result_id": id})
		got := read(t, visiting, map[string]any{"result_id": id})
		if got.Content != want.Content || got.IsError != want.IsError {
			t.Errorf("%s：\n got %q\nwant %q", id, got.Content, want.Content)
		}
		if visiting.full != 0 {
			t.Errorf("%s 仍載入了整段對話", id)
		}
	}
}
