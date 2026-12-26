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

func fileInvocation(root, name string, arguments map[string]any) tools.Invocation {
	return tools.Invocation{
		WorkspaceRoot: root,
		Call:          domain.ToolCall{ID: "call_test", Name: name, Arguments: arguments},
	}
}

func TestWriteToolRefusesImplicitOverwriteAndPreservesFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "existing.txt")
	if err := os.WriteFile(path, []byte("original"), 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	result, err := NewWriteTool(1024).Execute(context.Background(), fileInvocation(root, "file_write", map[string]any{
		"path": "existing.txt", "content": "replacement",
	}), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !result.IsError {
		t.Fatalf("implicit overwrite succeeded: %+v", result)
	}
	if !strings.Contains(result.Content, "existing.txt 已存在") || !strings.Contains(result.Content, "overwrite=true") {
		t.Fatalf("沒有說明檔案已存在與補救方式：%s", result.Content)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "original" {
		t.Fatalf("existing file changed to %q", data)
	}
}

func TestWriteToolReportsResultMetricsForLifecycleVerification(t *testing.T) {
	root := t.TempDir()
	result, err := NewWriteTool(1024).Execute(context.Background(), fileInvocation(root, "file_write", map[string]any{
		"path": "metrics.txt", "content": "甲乙\nABC",
	}), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	if result.Details["unicode_characters"] != 6 || result.Details["lines"] != 2 || result.Details["bytes"] != 10 {
		t.Fatalf("metrics = %+v", result.Details)
	}
	if !strings.Contains(result.Content, "6 Unicode characters") {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestEditToolPreconditionFailureDoesNotPartiallyWrite(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "edit.txt")
	if err := os.WriteFile(path, []byte("one one"), 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	result, err := NewEditTool(1024).Execute(context.Background(), fileInvocation(root, "file_edit", map[string]any{
		"path": "edit.txt", "old_text": "one", "new_text": "two",
		"replace_all": true, "expected_replacements": 1,
	}), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "precondition") {
		t.Fatalf("result = %+v", result)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "one one" {
		t.Fatalf("file was partially edited: %q", data)
	}
}

func TestReadToolRejectsWorkspaceTraversal(t *testing.T) {
	root := t.TempDir()
	result, err := NewReadTool(1024).Execute(context.Background(), fileInvocation(root, "file_read", map[string]any{
		"path": "../outside.txt",
	}), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "escapes") {
		t.Fatalf("traversal result = %+v", result)
	}
}

// 模型把 end_line 當成「要讀幾行」是實測到的行為（連續三次 start_line=400、
// end_line=170）。錯誤訊息要說出正確的意思與這次該填什麼，否則只能猜著重試——
// 每次工具呼叫都要先失敗一輪。
func TestFileReadRejectsLineRangeWithActionableMessage(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("a\nb\nc\n"), 0o640); err != nil {
		t.Fatalf("write: %v", err)
	}
	result, err := NewReadTool(64*1024).Execute(context.Background(), fileInvocation(root, "file_read", map[string]any{
		"path": "sample.txt", "start_line": 400, "end_line": 170,
	}), nil)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !result.IsError {
		t.Fatal("end_line 小於 start_line 應該失敗")
	}
	// 收到什麼、正確的意思是什麼、這次該填什麼——三件事都要在訊息裡。
	for _, want := range []string{"400", "170", "絕對行號", "end_line=569"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("錯誤訊息應包含 %q 讓模型能直接改正：%s", want, result.Content)
		}
	}
}

func TestReadToolFormatsLinesAndHandlesUnreadableContent(t *testing.T) {
	root := t.TempDir()
	long := strings.Repeat("長", 1_000)
	for name, content := range map[string]string{"plain.txt": "甲\n\n  乙\n", "minified.js": long + "\n第二行\n", "image.bin": "GIF\x00資料"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(arguments map[string]any) domain.ToolExecution {
		t.Helper()
		result, err := NewReadTool(1_024).Execute(context.Background(), fileInvocation(root, "file_read", arguments), nil)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := read(map[string]any{"path": "plain.txt"}); result.Content != "1\t甲\n2\t\n3\t  乙\n" {
		t.Errorf("內容 = %q", result.Content)
	}
	// 單行超過上限時仍要讀到開頭，並能從下一行繼續。
	result := read(map[string]any{"path": "minified.js"})
	if !utf8.ValidString(result.Content) || !strings.HasPrefix(result.Content, "1\t長長") || !strings.Contains(result.Content, "第 1 行共 3000 bytes") || !strings.Contains(result.Content, "start_line=2") {
		t.Errorf("過長的行 = %q", result.Content)
	}
	if result := read(map[string]any{"path": "minified.js", "start_line": 2.0}); result.Content != "2\t第二行\n" {
		t.Errorf("繼續讀取 = %q", result.Content)
	}
	if result := read(map[string]any{"path": "image.bin"}); !result.IsError || !strings.Contains(result.Content, "二進位") {
		t.Errorf("二進位檔案 = %q", result.Content)
	}
}

func TestWriteToolExplainsMissingParentDirectory(t *testing.T) {
	root := t.TempDir()
	arguments := map[string]any{"path": "reports/2026/summary.txt", "content": "內容"}
	result, err := NewWriteTool(1024).Execute(context.Background(), fileInvocation(root, "file_write", arguments), nil)
	if err != nil || !result.IsError || !strings.Contains(result.Content, "reports/2026 不存在") || !strings.Contains(result.Content, "create_parent=true") {
		t.Fatalf("缺少目錄的說明 = %+v，%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(root, "reports")); !os.IsNotExist(err) {
		t.Fatalf("未要求時不應建立目錄：%v", err)
	}
	arguments["create_parent"] = true
	if result, err = NewWriteTool(1024).Execute(context.Background(), fileInvocation(root, "file_write", arguments), nil); err != nil || result.IsError {
		t.Fatalf("依說明重試仍失敗：%+v，%v", result, err)
	}
}
