package filestore

import (
	"AgenticService/src/domain"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// 磁碟寫滿時可能只寫進半筆。留著它，這個對話就再也無法讀寫，釋出空間也不會恢復。
func TestAppendUndoesItsOwnPartialWrite(t *testing.T) {
	root := t.TempDir()
	repository, err := NewSessionRepository(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	session, err := repository.Create(ctx, "agent", domain.CreateSessionInput{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "sessions", session.ID, sessionEntriesFile)
	add := func(content string) (int64, error) {
		saved, err := repository.AppendEntry(ctx, session.ID, domain.SessionEntry{
			Type: domain.SessionEntryMessage, Message: &domain.Message{Role: "user", Content: content},
		})
		return saved.Sequence, err
	}
	read := func() string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if _, err := add("一"); err != nil {
		t.Fatal(err)
	}
	before := read()

	partial := func(file *os.File, data []byte) (int, error) {
		n, _ := file.Write(data[:len(data)/2])
		return n, syscall.ENOSPC
	}
	repository.writeFile = partial
	if _, err := add("二"); err == nil || !strings.Contains(err.Error(), syscall.ENOSPC.Error()) {
		t.Fatalf("寫入失敗沒有回報：%v", err)
	}
	if read() != before {
		t.Fatalf("留下半筆內容：%q", read())
	}
	repository.writeFile = nil
	if sequence, err := add("三"); err != nil || sequence != 2 {
		t.Fatalf("釋出空間後仍無法寫入：%d %v", sequence, err)
	}
	messages, err := repository.ListMessages(ctx, session.ID)
	if err != nil || len(messages) != 2 || messages[1].Content != "三" {
		t.Fatalf("%+v %v", messages, err)
	}

	// 期間有其他寫入時，無法分辨哪些是自己的內容，必須保留原檔。
	complete := read()
	repository.writeFile = func(file *os.File, data []byte) (int, error) {
		n, err := partial(file, data)
		_, _ = file.WriteString("其他內容")
		return n, err
	}
	if _, err := add("四"); err == nil {
		t.Fatal("寫入失敗沒有回報")
	}
	if got := read(); !strings.HasPrefix(got, complete) || !strings.HasSuffix(got, "其他內容") {
		t.Fatalf("移除了不屬於自己的內容：%q", got)
	}
	// 來源不明的尾筆仍拒絕追加。
	repository.writeFile = nil
	kept := read()
	if _, err := add("五"); err == nil || read() != kept {
		t.Fatalf("在不明尾筆後繼續寫入：%v", err)
	}
}
