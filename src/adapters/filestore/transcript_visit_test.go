package filestore

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"AgenticService/src/domain"
)

func visitedMessages(t *testing.T, repository *SessionRepository, sessionID, containing string) []domain.Message {
	t.Helper()
	messages := []domain.Message{}
	if err := repository.VisitMessages(t.Context(), sessionID, containing, func(message domain.Message) error {
		messages = append(messages, message)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return messages
}

func visitFixture(t *testing.T) (*SessionRepository, string, func(domain.SessionEntry)) {
	t.Helper()
	repository, err := NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := repository.Create(t.Context(), "agent", domain.CreateSessionInput{WorkspaceID: "workspace"})
	if err != nil {
		t.Fatal(err)
	}
	return repository, session.ID, func(entry domain.SessionEntry) {
		t.Helper()
		if _, err := repository.AppendEntry(t.Context(), session.ID, entry); err != nil {
			t.Fatal(err)
		}
	}
}

// 逐筆走訪必須與整份讀取完全相同，包含反覆撤回與跨越多段讀取的長內容。
func TestVisitTranscriptMatchesFullRead(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 11))
	for round := range 6 {
		repository, sessionID, add := visitFixture(t)
		var users []string
		for index := range 60 {
			id := fmt.Sprintf("m%d", index)
			switch random.IntN(6) {
			case 0:
				users = append(users, id)
				add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: id, Role: "user", Content: "問題 <" + id + ">"}})
			case 1:
				if len(users) > 0 {
					add(domain.SessionEntry{Type: domain.SessionEntryMessagesRetracted, Data: map[string]any{"from_message_id": users[len(users)-1]}})
					users = users[:len(users)-1]
				}
			case 2:
				add(domain.SessionEntry{Type: domain.SessionEntryToolFinished, Data: map[string]any{"text": strings.Repeat("略", 3000)}})
			default:
				add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: id, Role: "tool", ToolCallID: "c" + id,
					Content: strings.Repeat("內容\n", random.IntN(12_000)), Metadata: map[string]any{"n": 1.0}}})
			}
		}
		if round%3 == 2 {
			// 撤回不在對話裡的訊息時沒有作用，走訪要改讀整份內容才能判斷。
			add(domain.SessionEntry{Type: domain.SessionEntryMessagesRetracted, Data: map[string]any{"from_message_id": "missing"}})
		}
		wantMessages, err := repository.ListMessages(t.Context(), sessionID)
		if err != nil {
			t.Fatal(err)
		}
		wantEntries, err := repository.ListEntries(t.Context(), sessionID)
		if err != nil {
			t.Fatal(err)
		}
		for _, cached := range []bool{true, false} {
			if !cached {
				repository.indexes.delete(sessionID)
			}
			if got := visitedMessages(t, repository, sessionID, ""); !reflect.DeepEqual(got, wantMessages) {
				t.Fatalf("第 %d 輪（索引 %v）：訊息 %d 則，應為 %d 則", round, cached, len(got), len(wantMessages))
			}
			entries := []domain.SessionEntry{}
			if err := repository.VisitEntries(t.Context(), sessionID, func(entry domain.SessionEntry) error {
				entries = append(entries, entry)
				return nil
			}); err != nil || !reflect.DeepEqual(entries, wantEntries) {
				t.Fatalf("第 %d 輪（索引 %v）：紀錄 %d 筆，應為 %d 筆：%v", round, cached, len(entries), len(wantEntries), err)
			}
		}
	}
}

// 篩選只能略過一定不含搜尋文字的訊息；漏掉任何一則都會讓搜尋少結果。
func TestVisitMessagesFilterNeverHidesAMatch(t *testing.T) {
	contents := []string{
		"Plain REPORT text", "中文報告與 Report", "a<b && c>d", `quote "x" and \ slash`, "line\nbreak\tTab", "\u2028sep", "K 度（Kelvin）", "İstanbul", "ÀÉÎ Ünï",
		"ＦＵＬＬ width", "Ω Σ ς", "無關", "", "x\u0001y", "Ǆ ǅ", "ϴ", "🙂 Emoji",
	}
	repository, sessionID, add := visitFixture(t)
	for index, content := range contents {
		add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: fmt.Sprint(index), Role: "tool", Content: content}})
	}
	needles := []string{"不存在的內容", "report", "REPORT", "報告", `"x"`, `\ s`, "<b", "&&", "line\nb", "\t", "\u2028", "k 度", "istanbul", "àéî", "ｆｕｌｌ", "σ", "ǆ", "θ", "🙂 e", "x\u0001", "n"}
	for _, content := range contents {
		letters := []rune(content)
		for start := range letters {
			needles = append(needles, string(letters[start:min(start+3, len(letters))]))
		}
	}
	skipped := 0
	for _, needle := range needles {
		visited := map[string]bool{}
		for _, message := range visitedMessages(t, repository, sessionID, needle) {
			visited[message.ID] = true
		}
		skipped += len(contents) - len(visited)
		for index, content := range contents {
			if strings.Contains(strings.ToLower(content), strings.ToLower(needle)) && !visited[fmt.Sprint(index)] {
				t.Errorf("搜尋 %q 漏掉 %q", needle, content)
			}
		}
	}
	if got := visitedMessages(t, repository, sessionID, "不存在的內容"); len(got) > 3 {
		t.Errorf("沒有符合的內容時仍解碼了 %d 則", len(got))
	}
	if skipped == 0 {
		t.Error("篩選沒有作用")
	}
}

// visit 可能在等待網路；期間必須能繼續寫入同一個對話，新增的內容不影響這次走訪。
func TestVisitTranscriptDoesNotHoldTheLock(t *testing.T) {
	repository, sessionID, add := visitFixture(t)
	for index := range 4 {
		add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: fmt.Sprint(index), Role: "tool", Content: strings.Repeat("長", 100_000)}})
	}
	count := 0
	if err := repository.VisitMessages(t.Context(), sessionID, "", func(domain.Message) error {
		count++
		add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: fmt.Sprint("new", count), Role: "tool"}})
		return nil
	}); err != nil || count != 4 {
		t.Fatalf("走訪了 %d 則：%v", count, err)
	}
	if got := len(visitedMessages(t, repository, sessionID, "")); got != 8 {
		t.Fatalf("新增後應有 8 則，實際 %d 則", got)
	}
	stop := errors.New("stop")
	count = 0
	if err := repository.VisitMessages(t.Context(), sessionID, "", func(domain.Message) error { count++; return stop }); !errors.Is(err, stop) || count != 1 {
		t.Fatalf("visit 的錯誤必須中止走訪：%d、%v", count, err)
	}
}

// 走訪途中對話被刪除或檔案被換掉時必須失敗，不能回傳別的內容或當成已經讀完。
func TestVisitTranscriptFailsWhenTheFileIsReplaced(t *testing.T) {
	for name, change := range map[string]func(*SessionRepository, string, string) error{
		"刪除": func(repository *SessionRepository, sessionID, _ string) error {
			return repository.Delete(t.Context(), sessionID)
		},
		"縮短": func(_ *SessionRepository, _, path string) error { return os.Truncate(path, 10) },
		"換掉": func(_ *SessionRepository, _, path string) error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(path+".new", data, 0o600); err != nil {
				return err
			}
			return os.Rename(path+".new", path)
		},
	} {
		repository, sessionID, add := visitFixture(t)
		for index := range 4 {
			add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: fmt.Sprint(index), Role: "tool", Content: strings.Repeat("長", 100_000)}})
		}
		directory, err := repository.sessionDir(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		err = repository.VisitMessages(t.Context(), sessionID, "", func(domain.Message) error {
			if count++; count == 1 {
				return change(repository, sessionID, filepath.Join(directory, sessionEntriesFile))
			}
			return nil
		})
		if err == nil || count == 4 {
			t.Errorf("%s：走訪了 %d 則仍回報成功（%v）", name, count, err)
		}
	}
}

// 序號不遞增的舊檔案無法建立索引，仍要能完整讀取。
func TestVisitTranscriptWithoutUsableIndex(t *testing.T) {
	repository, sessionID, _ := visitFixture(t)
	directory, err := repository.sessionDir(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	for _, sequence := range []int{3, 1, 2} {
		fmt.Fprintf(&lines, `{"id":"e%d","sequence":%d,"type":"message","message":{"id":"m%d","role":"user","content":"x"}}`+"\n", sequence, sequence, sequence)
	}
	if err := os.WriteFile(filepath.Join(directory, sessionEntriesFile), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := visitedMessages(t, repository, sessionID, ""); len(got) != 3 || got[0].ID != "m3" {
		t.Fatalf("內容不正確：%+v", got)
	}
	count := 0
	if err := repository.VisitEntries(t.Context(), sessionID, func(domain.SessionEntry) error { count++; return nil }); err != nil || count != 3 {
		t.Fatalf("紀錄 %d 筆：%v", count, err)
	}
	if err := repository.VisitMessages(t.Context(), "missing", "", func(domain.Message) error { return nil }); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("不存在的對話應回報找不到：%v", err)
	}
}
