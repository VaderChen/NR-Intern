package files

import (
	"AgenticService/src/domain"
	"AgenticService/src/tools"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// 掃描緩衝區會跨檔案重複使用：先前的預覽不可被後面的內容覆寫，超過緩衝區的長行、
// 二進位檔、大小寫與欄位位置都要維持原本的結果。
func TestSearchKeepsResultsWhileReusingBuffers(t *testing.T) {
	root := t.TempDir()
	long := strings.Repeat("長", 40_000)
	for name, content := range map[string]string{
		"a.txt":      "第一行\r\n  製令 ORDER-1 完成  \n",
		"b.txt":      long + " order-2\nZZZZZZZZZZZZZZZZZZZZZZZZZZZZ",
		"c.bin":      "order-3\x00binary\n",
		"d.txt":      strings.Repeat("無關內容\n", 600) + "Order-4",
		"order.html": "沒有符合的內容",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	search := func(arguments map[string]any) []SearchMatch {
		t.Helper()
		result, err := NewSearchTool(8<<20, 100).Execute(context.Background(), tools.Invocation{WorkspaceRoot: root, Call: domain.ToolCall{ID: "call", Name: "file_search", Arguments: arguments}}, nil)
		if err != nil || result.IsError {
			t.Fatalf("搜尋失敗：%v %s", err, result.Content)
		}
		matches := result.Details["matches"].([]SearchMatch)
		return matches
	}
	want := []SearchMatch{
		{Path: "a.txt", Line: 2, Column: len("  製令 ") + 1, Preview: "製令 ORDER-1 完成"},
		{Path: "b.txt", Line: 1, Column: len(long) + 2, Preview: "…" + strings.Repeat("長", 131) + " order-2"},
		{Path: "d.txt", Line: 601, Column: 1, Preview: "Order-4"},
	}
	for name, arguments := range map[string]map[string]any{
		"text":  {"query": "ORDER-"},
		"regex": {"query": `order-\d`, "mode": "regex"},
	} {
		got := search(arguments)
		if len(got) != len(want) {
			t.Fatalf("%s：%d 筆結果，應為 %d 筆", name, len(got), len(want))
		}
		for index := range want {
			if got[index] != want[index] {
				t.Errorf("%s：第 %d 筆為 %s:%d:%d（預覽 %d 字），應為 %s:%d:%d", name, index+1, got[index].Path, got[index].Line, got[index].Column, len(got[index].Preview), want[index].Path, want[index].Line, want[index].Column)
			}
		}
	}
	if got := search(map[string]any{"query": "Order-4", "case_sensitive": true}); len(got) != 1 || got[0].Path != "d.txt" {
		t.Errorf("區分大小寫的結果 = %v", got)
	}
	if got := search(map[string]any{"query": "ORDER", "mode": "filename"}); len(got) != 1 || got[0].Path != "order.html" || got[0].Column != 1 {
		t.Errorf("檔名搜尋的結果 = %v", got)
	}
}

func searchContent(t *testing.T, tool *SearchTool, root string, arguments map[string]any) domain.ToolExecution {
	t.Helper()
	result, err := tool.Execute(context.Background(), fileInvocation(root, "file_search", arguments), nil)
	if err != nil || result.IsError {
		t.Fatalf("搜尋失敗：%v %s", err, result.Content)
	}
	return result
}

// 模型看到的內容依檔案分組，並說明結果是否完整。
func TestSearchContentIsGroupedAndReportsLimits(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"a.txt": "製令 1\n無關\n  製令 2", "b/c.txt": "製令 3", "z\n.txt": "製令 4", "large.txt": strings.Repeat("製令 5\n", 200),
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Skip(err) // 檔案系統不接受含換行的檔名。
		}
	}
	tool := NewSearchTool(1_000, 100)
	for name, test := range map[string]struct {
		arguments map[string]any
		want      string
		truncated bool
	}{
		"all": {map[string]any{"query": "製令"},
			"a.txt\n1:1: 製令 1\n3:3: 製令 2\n\nb/c.txt\n1:1: 製令 3\n\n\"z\\n.txt\"\n1:1: 製令 4\n[1 個檔案超過 1000 bytes，未搜尋內容。]\n", false},
		"limited": {map[string]any{"query": "製令", "max_results": 1},
			"a.txt\n1:1: 製令 1\n[已達 1 筆上限，可能還有其他結果；請縮小 path 或 include，或提高 max_results。]\n", true},
		"none": {map[string]any{"query": "沒有", "path": "b"}, "沒有符合的結果（已搜尋 1 個檔案）。\n", false},
		// 檔名搜尋不讀內容，大檔案也要列出。
		"filename": {map[string]any{"query": ".txt", "mode": "filename"}, "a.txt\nb/c.txt\nlarge.txt\n\"z\\n.txt\"\n", false},
	} {
		result := searchContent(t, tool, root, test.arguments)
		if result.Content != test.want || result.Details["truncated"] != test.truncated {
			t.Errorf("%s：truncated=%v\n得到 %q\n預期 %q", name, result.Details["truncated"], result.Content, test.want)
		}
	}
	result := searchContent(t, NewSearchTool(0, 1), root, map[string]any{"query": "製令"})
	if result.Details["truncated"] != true || result.Details["files_scanned"] != 1 || !strings.Contains(result.Content, "已達 1 個檔案的搜尋上限") {
		t.Errorf("檔案數上限沒有回報：%s", result.Content)
	}
}

func TestPreviewLineKeepsTheMatch(t *testing.T) {
	long := strings.Repeat("前", 500) + "目標" + strings.Repeat("後", 500)
	for name, test := range map[string]struct{ line, contains string }{
		"middle": {long, "目標"}, "start": {"目標" + long, "目標前"}, "end": {strings.Repeat("前", 500) + "目標", "前目標"},
	} {
		column := strings.LastIndex(test.line, "目標")
		if name == "start" {
			column = 0
		}
		preview := previewLine([]byte(test.line), column)
		if !strings.Contains(preview, test.contains) || len(preview) > maxPreviewBytes+16 || !utf8.ValidString(preview) {
			t.Errorf("%s：%d bytes，%q", name, len(preview), preview)
		}
	}
	// 轉成小寫可能改變長度，欄位因此可能超出原本的行。
	if preview := previewLine([]byte(long), len(long)+50); !utf8.ValidString(preview) {
		t.Error("預覽不是有效的文字")
	}
}
