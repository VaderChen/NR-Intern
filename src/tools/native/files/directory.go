package files

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/internal/toolutil"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type DirectoryListTool struct {
	MaxOutputBytes int
	MaxEntries     int
}

type DirectoryCreateTool struct{}

func NewDirectoryListTool(maxOutputBytes, maxEntries int) *DirectoryListTool {
	if maxOutputBytes <= 0 {
		maxOutputBytes = 512 * 1024
	}
	if maxEntries <= 0 {
		maxEntries = 10_000
	}
	return &DirectoryListTool{MaxOutputBytes: maxOutputBytes, MaxEntries: maxEntries}
}

func NewDirectoryCreateTool() *DirectoryCreateTool { return &DirectoryCreateTool{} }

func (t *DirectoryListTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:         "directory_list",
		Label:        "列出目錄",
		Version:      "1.0.0",
		Category:     "files",
		Description:  "列出 Project／Session Sandbox 內的目錄內容。大型範圍先用非遞迴或 max_depth 1–2、max_entries 200 以內做淺層盤點，再用搜尋縮小範圍；不追蹤目錄 symlink。",
		Platforms:    []string{"darwin", "linux", "windows"},
		Capabilities: []string{"directory", "recursive", "metadata", "workspace-sandbox", "bounded-output"},
		ReadOnly:     true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":        map[string]any{"type": "string", "default": "."},
				"recursive":   map[string]any{"type": "boolean", "default": false},
				"max_depth":   map[string]any{"type": "integer", "minimum": 1, "maximum": 64, "default": 2},
				"max_entries": map[string]any{"type": "integer", "minimum": 1, "maximum": t.MaxEntries, "default": 200},
			},
		},
	}
}

func (t *DirectoryListTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	sandboxRoots := invocation.SandboxRoots()
	path, err := toolutil.ResolvePathInRoots(sandboxRoots, toolutil.String(invocation.Call.Arguments, "path"), true)
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return fileFailure(invocation.Call, "path is not a directory"), nil
	}
	recursive := toolutil.Bool(invocation.Call.Arguments, "recursive", false)
	maxDepth := toolutil.Int(invocation.Call.Arguments, "max_depth", 2, 1, 64)
	limit := toolutil.Int(invocation.Call.Arguments, "max_entries", 200, 1, t.MaxEntries)
	display := toolutil.PathDisplay(sandboxRoots)
	// 每項一行並以 Tab 分隔。結果會留在對話歷史中反覆送出，逐項重複欄位名稱只會增加 token。
	var output strings.Builder
	fmt.Fprintf(&output, "%s\ntype\tbytes\tmodified_utc\tpath\n", printablePath(display(path)))
	count, unreadable := 0, 0
	nextStep := ""
	var visit func(string, int) error
	visit = func(directory string, depth int) error {
		entries, err := os.ReadDir(directory)
		if err != nil {
			if depth == 1 {
				return err
			}
			unreadable++ // 沒有權限的子目錄不影響其他結果。
			return nil
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if count >= limit {
				nextStep = "結果已達項目上限；請縮小 path/max_depth，或改用 file_search 定位相關檔案，不要逐檔展開整個目錄。"
				return fs.SkipAll
			}
			entryPath := filepath.Join(directory, entry.Name())
			entryInfo, err := entry.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue // 列舉期間已被刪除。
			}
			if err != nil {
				return err
			}
			entryType, size := "file", strconv.FormatInt(entryInfo.Size(), 10)
			switch {
			case entry.Type()&os.ModeSymlink != 0:
				entryType, size = "symlink", "-"
			case entryInfo.IsDir():
				entryType, size = "dir", "-"
			case !entryInfo.Mode().IsRegular():
				entryType, size = "other", "-"
			}
			line := entryType + "\t" + size + "\t" + entryInfo.ModTime().UTC().Format("2006-01-02 15:04") + "\t" + printablePath(display(entryPath)) + "\n"
			if output.Len()+len(line) > t.MaxOutputBytes {
				nextStep = "結果已達輸出上限；請縮小 path/max_depth，或改用 file_search 定位相關檔案，不要逐檔展開整個目錄。"
				return fs.SkipAll
			}
			output.WriteString(line)
			count++
			if recursive && entryType == "dir" && depth < maxDepth {
				if err := visit(entryPath, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(path, 1); err != nil && !errors.Is(err, fs.SkipAll) {
		if ctx.Err() != nil {
			return domain.ToolExecution{}, ctx.Err()
		}
		return fileFailure(invocation.Call, err.Error()), nil
	}
	fmt.Fprintf(&output, "[共 %d 項]\n", count)
	if unreadable > 0 {
		fmt.Fprintf(&output, "[%d 個子目錄無法讀取，未列出內容]\n", unreadable)
	}
	if nextStep != "" {
		output.WriteString("[" + nextStep + "]\n")
	}
	return domain.ToolExecution{ToolCallID: invocation.Call.ID, ToolName: invocation.Call.Name, Content: output.String(), Details: map[string]any{"count": count, "truncated": nextStep != "", "unreadable": unreadable}}, nil
}

func (t *DirectoryCreateTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:               "directory_create",
		Label:              "建立目錄",
		Version:            "1.0.0",
		Category:           "files",
		Description:        "在 Project／Session Sandbox 內建立目錄，可一併建立缺少的父目錄。",
		Platforms:          []string{"darwin", "linux", "windows"},
		Capabilities:       []string{"directory", "create", "workspace-sandbox", "workspace-contained"},
		RequiresPermission: true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":    map[string]any{"type": "string"},
				"parents": map[string]any{"type": "boolean", "default": true},
			},
			"required": []string{"path"},
		},
	}
}

func (t *DirectoryCreateTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	if err := ctx.Err(); err != nil {
		return domain.ToolExecution{}, err
	}
	requested := toolutil.String(invocation.Call.Arguments, "path")
	if requested == "" {
		return fileFailure(invocation.Call, "path is required"), nil
	}
	sandboxRoots := invocation.SandboxRoots()
	path, err := toolutil.ResolvePathInRoots(sandboxRoots, requested, false)
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}
	if toolutil.Bool(invocation.Call.Arguments, "parents", true) {
		err = os.MkdirAll(path, 0o750)
	} else {
		err = os.Mkdir(path, 0o750)
	}
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}
	return domain.ToolExecution{ToolCallID: invocation.Call.ID, ToolName: invocation.Call.Name, Content: fmt.Sprintf("created directory %s", toolutil.DisplayPathInRoots(sandboxRoots, path))}, nil
}
