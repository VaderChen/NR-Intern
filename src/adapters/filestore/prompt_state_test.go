package filestore

import (
	"AgenticService/src/domain"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPromptStateLivesAndDiesWithTheSession(t *testing.T) {
	repository, err := NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := repository.Create(t.Context(), "agent", domain.CreateSessionInput{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ReadPromptState(t.Context(), session.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("沒有紀錄時應為找不到：%v", err)
	}
	before, err := repository.Get(t.Context(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(repository.root, session.ID)
	for _, content := range []string{"第一次的內容比較長", "第二次"} {
		if err := repository.WritePromptState(t.Context(), session.ID, []byte(content)); err != nil {
			t.Fatal(err)
		}
		if data, err := repository.ReadPromptState(t.Context(), session.ID); err != nil || string(data) != content {
			t.Errorf("讀到 %q：%v", data, err)
		}
	}
	info, err := os.Stat(filepath.Join(directory, PromptStateFile))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("權限為 %v", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(directory, PromptStateFile+".tmp")); !os.IsNotExist(err) {
		t.Errorf("留下暫存檔：%v", err)
	}
	// 狀態不屬於對話內容，不能改變對話的最後活動時間或清單。
	if value, err := repository.Get(t.Context(), session.ID); err != nil || !value.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("最後活動時間由 %v 變成 %v：%v", before.UpdatedAt, value.UpdatedAt, err)
	}
	if err := repository.Delete(t.Context(), session.ID); err != nil {
		t.Fatal(err)
	}
	// Run 可能在刪除之後才結束，不能把已刪除的對話寫回來。
	if err := repository.WritePromptState(t.Context(), session.ID, []byte("晚到的內容")); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("已刪除的對話仍可寫入：%v", err)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Errorf("已刪除的對話目錄又出現：%v", err)
	}
	if err := repository.WritePromptState(t.Context(), "../outside", []byte("x")); err == nil {
		t.Error("接受了不合法的識別碼")
	}
}
