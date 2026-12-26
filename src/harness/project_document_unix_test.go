//go:build !windows

package harness

import (
	"AgenticService/src/internal/logging"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// 開啟沒有人寫入的具名管道會一直等待，不能讓 Run 停在這裡。
func TestProjectDocumentSkipsNamedPipe(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "AGENTS.md"), 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan string, 1)
	go func() { done <- loadProjectDocuments(documentSession(root), logging.Discard()).prompt(100_000) }()
	select {
	case got := <-done:
		if got != "" {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("停在具名管道")
	}
}
