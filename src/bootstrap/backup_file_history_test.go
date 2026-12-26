package bootstrap

import (
	"AgenticService/src/adapters/filestore"
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// 供還原用的檔案內容可能超過備份的總量上限，不可因此讓整份備份失敗；提示快取的狀態還原時已經過期。
// 其他位置的同名目錄與檔案仍要備份。
func TestBackupSkipsFileHistory(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "sessions", "session_1")
	history := filepath.Join(session, filestore.FileHistoryDirectory)
	kept := filepath.Join(session, "workspace", filestore.FileHistoryDirectory)
	for _, directory := range []string{history, kept} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(session, "session.json"), filepath.Join(kept, "note.txt"), filepath.Join(history, "large"),
		filepath.Join(session, filestore.PromptStateFile), filepath.Join(session, filestore.PromptStateFile+".tmp"), filepath.Join(session, "workspace", filestore.PromptStateFile)} {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// 稀疏檔案，不實際占用磁碟。
	if err := os.Truncate(filepath.Join(history, "large"), int64(maxRestoreExpandedBytes)+1); err != nil {
		t.Fatal(err)
	}
	data, err := (&Runtime{Config: Config{DataDir: root}}).Backup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range reader.File {
		names = append(names, entry.Name)
	}
	slices.Sort(names)
	want := []string{"manifest.json", "sessions/", "sessions/session_1/", "sessions/session_1/session.json", "sessions/session_1/workspace/",
		"sessions/session_1/workspace/file-history/", "sessions/session_1/workspace/file-history/note.txt", "sessions/session_1/workspace/prompt-state.json"}
	if !slices.Equal(names, want) {
		t.Errorf("備份內容：%v", names)
	}
}
