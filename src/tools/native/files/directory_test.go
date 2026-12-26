package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"AgenticService/src/domain"
)

func listContent(t *testing.T, tool *DirectoryListTool, root string, arguments map[string]any) domain.ToolExecution {
	t.Helper()
	result, err := tool.Execute(context.Background(), fileInvocation(root, "directory_list", arguments), nil)
	if err != nil || result.IsError {
		t.Fatalf("列出目錄失敗：%v %s", err, result.Content)
	}
	return result
}

func TestDirectoryListIsCompactAndBounded(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	for index := range 60 {
		if err := os.WriteFile(filepath.Join(root, "sub", fmt.Sprintf("f%02d.txt", index)), []byte("1234"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	date := regexp.MustCompile(`\d{4}-\d\d-\d\d \d\d:\d\d`)
	result := listContent(t, NewDirectoryListTool(0, 0), root, map[string]any{})
	if got := date.ReplaceAllString(result.Content, "T"); got != ".\ntype\tbytes\tmodified_utc\tpath\ndir\t-\tT\tsub\n[共 1 項]\n" {
		t.Fatalf("內容 = %q", got)
	}
	result = listContent(t, NewDirectoryListTool(0, 0), root, map[string]any{"path": "sub", "max_entries": 3.0})
	if got := date.ReplaceAllString(result.Content, "T"); !strings.HasPrefix(got, "sub\n") || !strings.Contains(got, "file\t4\tT\tsub/f00.txt\n") ||
		!strings.Contains(got, "[共 3 項]\n[結果已達項目上限") || result.Details["truncated"] != true {
		t.Fatalf("項目上限的內容 = %q %v", got, result.Details)
	}
	result = listContent(t, NewDirectoryListTool(1_000, 0), root, map[string]any{"recursive": true})
	listed := strings.Count(result.Content, "\tsub/")
	if len(result.Content) > 1_300 || listed < 10 || result.Details["count"] != listed+1 || !strings.Contains(result.Content, "[結果已達輸出上限") {
		t.Fatalf("輸出上限：%d bytes，%d 項，%v", len(result.Content), listed, result.Details)
	}
}

// 一個沒有權限的子目錄不應讓整次列舉失敗。
func TestDirectoryListSkipsUnreadableSubdirectories(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "a-locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("目前的平台或帳號不受目錄權限限制")
	}
	result := listContent(t, NewDirectoryListTool(0, 0), root, map[string]any{"recursive": true})
	if !strings.Contains(result.Content, "b.txt") || !strings.Contains(result.Content, "[1 個子目錄無法讀取，未列出內容]") {
		t.Fatalf("內容 = %q", result.Content)
	}
}
