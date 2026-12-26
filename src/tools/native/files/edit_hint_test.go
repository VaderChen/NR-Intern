package files

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func editFile(t *testing.T, content string, arguments map[string]any) (domain.ToolExecution, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	arguments["path"] = "a.txt"
	result, err := NewEditTool(0).Execute(context.Background(), fileInvocation(root, "file_edit", arguments), nil)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return result, string(updated)
}

// 只替換第一處時，要讓模型知道其他相同文字的位置，否則會以為全部都改了。
func TestEditReportsOtherOccurrences(t *testing.T) {
	result, updated := editFile(t, "甲\nport=1\n乙\nport=1\nport=1\n", map[string]any{"old_text": "port=1", "new_text": "port=2\nhost=x"})
	if result.IsError || updated != "甲\nport=2\nhost=x\n乙\nport=1\nport=1\n" ||
		!strings.Contains(result.Content, "另有 2 處相同文字沒有修改（第 5、6 行）") {
		t.Fatalf("%q %q", updated, result.Content)
	}
	result, _ = editFile(t, strings.Repeat("x\n", 9), map[string]any{"old_text": "x\n", "new_text": "y\n"})
	if !strings.Contains(result.Content, "另有 8 處相同文字沒有修改（第 2、3、4、5、6 行 等）") {
		t.Fatalf("%q", result.Content)
	}
	for _, arguments := range []map[string]any{
		{"old_text": "x", "new_text": "y", "replace_all": true},
		{"old_text": "x\nz", "new_text": "y"},
	} {
		if result, _ := editFile(t, "x\nz\nx\n", arguments); result.IsError || strings.Contains(result.Content, "另有") {
			t.Errorf("%v: %q", arguments, result.Content)
		}
	}
}

func TestEditExplainsMissingText(t *testing.T) {
	content := "func a() {\n\treturn 1\n}\n\nfunc b() {\n\treturn 2\n}\n"
	for oldText, want := range map[string]string{
		"func b() {\n    return 2\n}":                  "第 5 行起有只差縮排或空白的內容",
		"5\tfunc b() {\n6\t\treturn 2":                 "「行號與 Tab」",
		"func b() {\n\treturn 3\n}":                    "old_text 的第一行出現在第 5 行",
		"func c() {":                                   "檔案中沒有相近的內容",
		"\n\n\n\n":                                     "was not found",
		"}\n\nfunc b() {\n\treturn 2\n}\n\nfunc c() {": "old_text 的第一行出現在第 3 行",
	} {
		result, updated := editFile(t, content, map[string]any{"old_text": oldText, "new_text": "x"})
		if !result.IsError || updated != content || !strings.Contains(result.Content, want) {
			t.Errorf("%q: %q", oldText, result.Content)
		}
	}
}

// file_read 不顯示 CR，模型只能以 LF 填寫；跨行編輯 CRLF 檔案時沿用原本的換行。
func TestEditKeepsCRLF(t *testing.T) {
	result, updated := editFile(t, "a\r\nb\r\nc\r\n", map[string]any{"old_text": "a\nb", "new_text": "a\nx\r\nb"})
	if result.IsError || updated != "a\r\nx\r\nb\r\nc\r\n" || !strings.Contains(result.Content, "CRLF") {
		t.Fatalf("%q %q", updated, result.Content)
	}
	if result, updated := editFile(t, "a\r\nb\r\n", map[string]any{"old_text": "a\r\nb", "new_text": "c"}); result.IsError || updated != "c\r\n" || strings.Contains(result.Content, "CRLF") {
		t.Fatalf("%q %q", updated, result.Content)
	}
}

func TestReadExplainsEmptyRange(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{"three.txt": "1\n2\n3\n", "empty.txt": ""} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		arguments map[string]any
		want      string
	}{
		{map[string]any{"path": "three.txt", "start_line": 4}, "[檔案只有 3 行，start_line=4 超過檔尾]\n"},
		{map[string]any{"path": "three.txt", "start_line": 3, "end_line": 9}, "3\t3\n"},
		{map[string]any{"path": "empty.txt"}, "[檔案是空的]\n"},
	} {
		result, err := NewReadTool(0).Execute(context.Background(), fileInvocation(root, "file_read", test.arguments), nil)
		if err != nil || result.IsError || result.Content != test.want {
			t.Errorf("%v: %q %v", test.arguments, result.Content, err)
		}
	}
}

// 判斷是否為文字時只看開頭一段；切在中文字中間不能當成二進位檔。
func TestCompareTreatsLongChineseFilesAsText(t *testing.T) {
	root := t.TempDir()
	for shift := range 3 {
		content := strings.Repeat("a", shift) + strings.Repeat("設備狀況正常\n", 800)
		for name, text := range map[string]string{"left.txt": content, "right.txt": content + "新增一行\n"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		result, err := NewCompareTool(0, 0).Execute(context.Background(), fileInvocation(root, "file_compare", map[string]any{"left_path": "left.txt", "right_path": "right.txt"}), nil)
		if err != nil || result.Details["binary"] != false || !strings.Contains(result.Content, "+新增一行") {
			t.Errorf("shift %d: %v %s", shift, err, fmt.Sprintf("%.120q", result.Content))
		}
	}
	if !isBinary([]byte("PNG\x00")) || !isBinary([]byte(strings.Repeat("a", 5_000)+"\xff\xfe"+strings.Repeat("a", 5_000))) {
		t.Error("binary content was treated as text")
	}
}
