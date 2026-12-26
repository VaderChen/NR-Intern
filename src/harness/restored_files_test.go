package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"AgenticService/src/ports"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type restoredHistory struct {
	ports.FileHistory
	paths []string
	err   error
}

func (h *restoredHistory) TakeRestored(context.Context, string) ([]string, error) {
	paths := h.paths
	h.paths = nil
	return paths, h.err
}

// 還原只告知一次，之後的執行沿用原位置的註記，也不把它標示為先前工作的狀態。
func TestRestoredFilesAreReportedToTheModel(t *testing.T) {
	session := testSession()
	history := &restoredHistory{}
	var requests []domain.ModelRequest
	model := &callbackModel{stream: func(request domain.ModelRequest) (domain.ModelResponse, error) {
		requests = append(requests, request)
		return domain.ModelResponse{Content: "完成"}, nil
	}}
	sessions := newMemorySessions(session)
	runner := &Runner{Model: model, Tools: &fakeTools{}, Sessions: sessions, SystemPrompt: "system", FileHistory: history,
		Context: &ContextManager{Model: model, Sessions: sessions, Logger: logging.Discard()}}
	run := func() domain.ModelRequest {
		t.Helper()
		if _, err := runner.Run(context.Background(), Input{Session: session, UserInput: "繼續"}, nil); err != nil {
			t.Fatal(err)
		}
		return requests[len(requests)-1]
	}
	count := func(request domain.ModelRequest, text string) int {
		found := 0
		for _, message := range request.History {
			found += strings.Count(message.Content, text)
		}
		return found
	}
	if request := run(); count(request, "還原了檔案") != 0 {
		t.Error("沒有還原時不應出現註記")
	}
	history.paths = []string{"/work/a.txt", "/work/換\n行.txt"}
	second := run()
	if count(second, "使用者還原了檔案") != 1 || count(second, "\n- /work/a.txt") != 1 || count(second, "\n- /work/換\uFFFD行.txt") != 1 {
		t.Errorf("註記不正確：%+v", second.History)
	}
	third := run()
	if count(third, "使用者還原了檔案") != 1 || count(third, "屬於先前的工作") != 0 {
		t.Errorf("下一個 Run 的註記不正確：%+v", third.History)
	}
	if status := comparePromptPrefix(fingerprintRequest(second), fingerprintRequest(third)).Status; status == "changed" {
		t.Error("沿用註記時不應改變提示開頭")
	}

	history.paths = nil
	for index := range 25 {
		history.paths = append(history.paths, fmt.Sprintf("/work/%d.txt", index))
	}
	if note := runner.restoredFilesNote(context.Background(), session.ID, logging.Discard()); strings.Count(note, "\n- /work/") != 20 || !strings.HasSuffix(note, "另有 5 個檔案") {
		t.Errorf("數量上限：%s", note)
	}
	history.err = errors.New("讀取失敗")
	if note := runner.restoredFilesNote(context.Background(), session.ID, logging.Discard()); note != "" {
		t.Errorf("讀取失敗時：%s", note)
	}
}
