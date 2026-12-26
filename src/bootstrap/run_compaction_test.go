package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"AgenticService/src/domain"
)

// 正常關閉後 runs.json 必須單獨就是完整紀錄；舊版本不認得異動檔。
func TestCloseMergesTheRunJournal(t *testing.T) {
	ctx, config := context.Background(), DefaultConfig()
	config.DataDir, config.RAMDisk.Enabled = t.TempDir(), false
	runtime, err := Build(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run_a", "run_b"} {
		if err := runtime.Runs.Save(ctx, domain.Run{ID: id, SessionID: "session_a", Status: domain.RunStatusCompleted, Input: "提問 " + id, CreatedAt: time.Unix(1, 0).UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	journal := filepath.Join(config.DataDir, "runs", "runs-journal.jsonl")
	if _, err := os.Stat(journal); err != nil {
		t.Fatalf("執行期間應有異動檔：%v", err)
	}
	if err := runtime.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Errorf("關閉後不應留下異動檔：%v", err)
	}
	data, err := os.ReadFile(filepath.Join(config.DataDir, "runs", "runs.json"))
	if err != nil || !strings.Contains(string(data), "提問 run_a") || !strings.Contains(string(data), "提問 run_b") {
		t.Errorf("runs.json 不完整：%s %v", data, err)
	}
}
