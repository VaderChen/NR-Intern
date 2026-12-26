package bootstrap

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestContinuationKeyPersistsPrivately(t *testing.T) {
	dir := t.TempDir()
	first, err := loadContinuationKey(dir)
	if err != nil || len(first) != continuationKeyBytes {
		t.Fatalf("建立金鑰：%d %v", len(first), err)
	}
	if again, err := loadContinuationKey(dir); err != nil || !bytes.Equal(first, again) {
		t.Fatalf("重新讀取的金鑰不同：%v", err)
	}
	path := filepath.Join(dir, continuationKeyFilename)
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("金鑰檔權限不符：%v %v", info, err)
	}
	// 損毀的檔案要能重新建立，不能讓服務無法啟動。
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rebuilt, err := loadContinuationKey(dir); err != nil || len(rebuilt) != continuationKeyBytes || bytes.Equal(rebuilt, first) {
		t.Fatalf("未重建損毀的金鑰：%v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*.tmp.*")); len(files) != 0 {
		t.Fatalf("留下暫存檔：%v", files)
	}
	if key, err := loadContinuationKey(""); key != nil || err != nil {
		t.Fatalf("沒有資料目錄時不應建立金鑰：%v", err)
	}
	if !slices.Contains(backupExcludedFiles, continuationKeyFilename) {
		t.Fatal("備份不可包含金鑰檔")
	}
}
