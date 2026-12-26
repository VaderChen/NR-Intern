package filestore

import (
	"AgenticService/src/domain"
	"bytes"
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// 判定為沒有大小寫的字元，不能是任何其他字元轉成小寫的結果，否則會漏掉符合的內容。
func TestCaselessNeedlesHaveNoOtherForm(t *testing.T) {
	for character := rune(0); character <= utf8.MaxRune; character++ {
		if lower := unicode.ToLower(character); utf8.ValidRune(character) && lower != character {
			if filter := newTextFilter(string(lower)); filter != nil && filter.caseless {
				t.Errorf("%U 轉成小寫後是 %U，卻判定為沒有大小寫", character, lower)
			}
		}
	}
	for text, want := range map[string]bool{"製令 01": true, "報告abc": false, "é": false, "한글": false, "2026-12": true} {
		if got := newTextFilter(text).caseless; got != want {
			t.Errorf("%q：%v", text, got)
		}
	}
	for _, text := range []string{"", `a"b`, `a\b`, "a<b", "a\nb", "\u2028", "\x7f", "\xff"} {
		if newTextFilter(text) != nil {
			t.Errorf("%q 不應該篩選", text)
		}
	}
}

// 已知只代表 <、>、& 與控制字元的跳脫不影響判斷；其他跳脫可能是任何字元，要保留給解碼後比對。
func TestTextFilterUnderstandsEscapes(t *testing.T) {
	for line, want := range map[string]bool{
		`{"content":"a \u003cb\u003e \u0026 \u0000"}`: false,
		`{"content":"\u2028\u2029\u007f"}`:            false,
		`{"content":"\u5831\u544a"}`:                  true,
		`{"content":"C:\\users"}`:                     true,
		`{"content":"\u00`:                            true,
		`{"content":"報告"}`:                            true,
	} {
		if got := newTextFilter("報告").mayContain([]byte(line)); got != want {
			t.Errorf("%s：%v", line, got)
		}
	}
}

// 不論搜尋文字落在哪裡、是否跨越讀取的分段，結果都必須與整份內容一次檢查相同。
func TestFileScanMatchesWholeContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "entries.jsonl")
	random := rand.New(rand.NewPCG(3, 4))
	base := func(size int) []byte {
		pieces := []string{"abc ", "中文內容", "é", "🙂", "K", "XYZ", `\n`, `\"`, "\n", "0123456789"}
		var data []byte
		for len(data) < size {
			data = append(data, pieces[random.IntN(len(pieces))]...)
		}
		return data
	}
	check := func(data []byte, needle string) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		want := bytes.Contains(bytes.ToLower(data), []byte(strings.ToLower(needle)))
		if got, err := newTextFilter(needle).fileMayContain(path); err != nil || got != want {
			t.Fatalf("%d 位元組、搜尋 %q：%v，應為 %v（%v）", len(data), needle, got, want, err)
		}
	}
	for _, size := range []int{0, 1, 100, scanChunkBytes - 1, scanChunkBytes, scanChunkBytes + 1, 3*scanChunkBytes + 17} {
		data := base(size)
		check(data, "找不到的文字")
		check(data, "missing-text")
	}
	for _, needle := range []string{"目標文字", "Target-Kelvin K", "É目🙂標"} {
		for _, shift := range []int{-40, -17, -9, -8, -7, -6, -5, -4, -3, -2, -1, 0, 1, 2, 3, 9} {
			for _, chunk := range []int{1, 2} {
				data := base(3 * scanChunkBytes)
				at := chunk*scanChunkBytes + shift
				check(append(append(append([]byte{}, data[:at]...), needle...), data[at:]...), needle)
			}
		}
	}
	// 不合法的內容也必須結束。
	check(bytes.Repeat([]byte{0x80}, 3*scanChunkBytes), "目標")
	// 長度為 0 的重疊不會發生；過長的搜尋文字改為逐則檢查。
	if got, err := newTextFilter(strings.Repeat("長", maxScanNeedle)).fileMayContain(path); err != nil || !got {
		t.Errorf("過長的搜尋文字：%v %v", got, err)
	}
}

// 沒有符合的對話不建立索引；其中一個對話損壞也不會讓整個搜尋失敗。
func TestVisitMessagesSkipsTranscriptsWithoutTheText(t *testing.T) {
	repository, sessionID, add := visitFixture(t)
	add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "1", Role: "user", Content: "a <b> & 報告"}})
	fresh := func() *SessionRepository {
		return &SessionRepository{root: repository.root}
	}
	quiet := fresh()
	if got := visitedMessages(t, quiet, sessionID, "沒有這段文字"); len(got) != 0 || len(quiet.indexes.items) != 0 {
		t.Errorf("沒有符合的內容時仍讀了 %d 則、建立 %d 個索引", len(got), len(quiet.indexes.items))
	}
	if got := visitedMessages(t, fresh(), sessionID, "報告"); len(got) != 1 {
		t.Errorf("符合的訊息有 %d 則", len(got))
	}
	path := filepath.Join(repository.root, sessionID, sessionEntriesFile)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"type":"message","seq`); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fresh().VisitMessages(t.Context(), sessionID, "沒有這段文字", func(domain.Message) error { return nil }); err != nil {
		t.Errorf("不相關的損壞不應該讓搜尋失敗：%v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := fresh().VisitMessages(canceled, sessionID, "報告", func(domain.Message) error { return nil }); err == nil {
		t.Error("取消後仍繼續")
	}
}

// 寫入 transcript 的編碼方式必須與篩選假設的相同：只有這些字元會變成 \u。
func TestTranscriptOnlyEscapesKnownCharacters(t *testing.T) {
	repository, sessionID, add := visitFixture(t)
	var content strings.Builder
	for character := rune(1); character < 0x3100; character++ {
		content.WriteRune(character)
	}
	content.WriteString("製令🙂Ａ")
	add(domain.SessionEntry{Type: domain.SessionEntryMessage, Message: &domain.Message{ID: "1", Role: "tool", Content: content.String(),
		ToolCalls: []domain.ToolCall{{ID: "c", Name: "x", Arguments: map[string]any{"text": "製令\n<b>"}}}}})
	data, err := os.ReadFile(filepath.Join(repository.root, sessionID, sessionEntriesFile))
	if err != nil {
		t.Fatal(err)
	}
	if hasUnknownEscape(data) {
		t.Error("transcript 出現篩選不認得的跳脫")
	}
}
