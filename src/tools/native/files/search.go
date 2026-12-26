package files

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/internal/toolutil"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type SearchTool struct {
	MaxFileBytes int64
	MaxFiles     int
}

type SearchMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Preview string `json:"preview,omitempty"`
}

func NewSearchTool(maxFileBytes int64, maxFiles int) *SearchTool {
	if maxFileBytes <= 0 {
		maxFileBytes = 2 * 1024 * 1024
	}
	if maxFiles <= 0 {
		maxFiles = 10_000
	}
	return &SearchTool{MaxFileBytes: maxFileBytes, MaxFiles: maxFiles}
}

func (t *SearchTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:         "file_search",
		Label:        "搜尋檔案",
		Version:      "1.0.0",
		Category:     "files",
		Description:  "在 Project／Session Sandbox 內依文字、正規表示式或檔名搜尋。大型目錄應先用 filename 或具體文字查詢、include/exclude_dirs 與 max_results 縮小候選集；不呼叫 grep、find 或其他 OS 指令。",
		Platforms:    []string{"darwin", "linux", "windows"},
		Capabilities: []string{"content-search", "regex", "filename-search", "workspace-sandbox"},
		ReadOnly:     true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":          map[string]any{"type": "string"},
				"path":           map[string]any{"type": "string", "default": "."},
				"mode":           map[string]any{"type": "string", "enum": []string{"text", "regex", "filename"}, "default": "text"},
				"include":        map[string]any{"type": "string", "description": "可選的 filepath glob，例如 *.go"},
				"case_sensitive": map[string]any{"type": "boolean", "default": false},
				"max_results":    map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "default": 50},
				"exclude_dirs":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"required": []string{"query"},
		},
	}
}

func (t *SearchTool) Execute(ctx context.Context, invocation tools.Invocation, sink ports.ToolUpdateSink) (domain.ToolExecution, error) {
	arguments := invocation.Call.Arguments
	sandboxRoots := invocation.SandboxRoots()
	query := toolutil.String(arguments, "query")
	if query == "" {
		return fileFailure(invocation.Call, "query is required"), nil
	}
	root, err := toolutil.ResolvePathInRoots(sandboxRoots, toolutil.String(arguments, "path"), true)
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}
	mode := strings.ToLower(toolutil.String(arguments, "mode"))
	if mode == "" {
		mode = "text"
	}
	caseSensitive := toolutil.Bool(arguments, "case_sensitive", false)
	include := toolutil.String(arguments, "include")
	maxResults := toolutil.Int(arguments, "max_results", 50, 1, 500)
	excluded := excludedDirectorySet(toolutil.StringSlice(arguments, "exclude_dirs"))
	matcher, err := buildMatcher(query, mode, caseSensitive)
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}

	matches := []SearchMatch{}
	scan := lineSearch{matcher: matcher, wholeText: mode == "text", yielded: time.Now()}
	display := toolutil.PathDisplay(sandboxRoots)
	filesScanned := 0
	filesSkipped := 0
	oversized := 0
	stopped := false
	incomplete := false
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			filesSkipped++
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root {
				if _, skip := excluded[strings.ToLower(entry.Name())]; skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			filesSkipped++
			return nil
		}
		relative := display(path)
		if !included(relative, entry.Name(), include) {
			return nil
		}
		var file *os.File
		stat := entry.Info
		if mode == "filename" {
			// 類型在列出目錄時已經知道，比對檔名不必再逐檔查詢。
			stat = nil
		} else if filesScanned < t.MaxFiles && entry.Type().IsRegular() {
			// 開啟後直接查詢大小，不必再依路徑找一次。無法開啟的檔案仍依路徑查詢，統計才會正確。
			if file, _ = os.Open(path); file != nil {
				defer file.Close()
				stat = file.Stat
			}
		}
		size, regular := int64(0), entry.Type().IsRegular()
		if stat != nil {
			info, infoErr := stat()
			if regular = infoErr == nil && info.Mode().IsRegular(); regular {
				size = info.Size()
			}
		}
		if !regular {
			filesSkipped++
			return nil
		}
		if size > t.MaxFileBytes {
			filesSkipped++
			oversized++
			return nil
		}
		if filesScanned >= t.MaxFiles {
			incomplete = true // 之後的檔案都不會搜尋，不必走訪完整個目錄。
			return fs.SkipAll
		}
		filesScanned++
		if filesScanned%250 == 0 && sink != nil {
			_ = sink(domain.ToolExecution{ToolCallID: invocation.Call.ID, ToolName: invocation.Call.Name, Details: map[string]any{"files_scanned": filesScanned, "matches": len(matches)}})
		}
		if mode == "filename" {
			if column := matcher([]byte(entry.Name())); column >= 0 {
				matches = append(matches, SearchMatch{Path: relative, Column: column + 1, Preview: entry.Name()})
			}
		} else {
			if file == nil {
				filesSkipped++
				return nil
			}
			fileMatches, searchErr := scan.file(ctx, file, size, relative, maxResults-len(matches))
			if searchErr != nil {
				filesSkipped++
				return nil
			}
			matches = append(matches, fileMatches...)
		}
		if len(matches) >= maxResults {
			stopped = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return domain.ToolExecution{}, err
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Path == matches[j].Path {
			return matches[i].Line < matches[j].Line
		}
		return matches[i].Path < matches[j].Path
	})
	notes := []string{}
	if stopped {
		notes = append(notes, fmt.Sprintf("已達 %d 筆上限，可能還有其他結果；請縮小 path 或 include，或提高 max_results。", maxResults))
	}
	if incomplete {
		notes = append(notes, fmt.Sprintf("已達 %d 個檔案的搜尋上限，其餘檔案未搜尋；請縮小 path 或 include。", t.MaxFiles))
	}
	if oversized > 0 {
		notes = append(notes, fmt.Sprintf("%d 個檔案超過 %d bytes，未搜尋內容。", oversized, t.MaxFileBytes))
	}
	return domain.ToolExecution{
		ToolCallID: invocation.Call.ID,
		ToolName:   invocation.Call.Name,
		Content:    formatMatches(matches, filesScanned, notes),
		Details: map[string]any{
			"matches":       matches,
			"match_count":   len(matches),
			"files_scanned": filesScanned,
			"files_skipped": filesSkipped,
			"truncated":     stopped || incomplete,
		},
	}, nil
}

// formatMatches 依檔案分組，格式與 rg --heading 相同：路徑一行，其後每筆為「行:欄: 內容」。
// 結果會留在對話歷史中反覆送出，逐筆重複欄位名稱與路徑只會增加 token。檔名搜尋每行一個路徑。
func formatMatches(matches []SearchMatch, filesScanned int, notes []string) string {
	var output strings.Builder
	if len(matches) == 0 {
		fmt.Fprintf(&output, "沒有符合的結果（已搜尋 %d 個檔案）。\n", filesScanned)
	}
	for index, match := range matches {
		if index == 0 || matches[index-1].Path != match.Path {
			if index > 0 && match.Line > 0 {
				output.WriteByte('\n')
			}
			output.WriteString(printablePath(match.Path))
			output.WriteByte('\n')
		}
		if match.Line > 0 {
			fmt.Fprintf(&output, "%d:%d: %s\n", match.Line, match.Column, match.Preview)
		}
	}
	for _, note := range notes {
		output.WriteString("[" + note + "]\n")
	}
	return output.String()
}

// printablePath 讓含有換行等控制字元的檔名仍只佔一行。
func printablePath(path string) string {
	if strings.ContainsFunc(path, unicode.IsControl) {
		return strconv.Quote(path)
	}
	return path
}

const (
	// 單行預覽的上限。壓縮過的程式或資料常是一整行，不設限時一筆結果就會佔滿整個輸出。
	maxPreviewBytes     = 400
	previewLeadingBytes = 120
)

// previewLine 回傳去除前後空白的行；過長時只取符合位置附近的內容。
func previewLine(line []byte, column int) string {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) <= maxPreviewBytes {
		return string(trimmed)
	}
	start := max(0, min(column, len(line))-previewLeadingBytes)
	end := min(len(line), start+maxPreviewBytes)
	start = max(0, end-maxPreviewBytes)
	for start > 0 && !utf8.RuneStart(line[start]) {
		start--
	}
	for end < len(line) && !utf8.RuneStart(line[end]) {
		end--
	}
	preview := string(bytes.TrimSpace(line[start:end]))
	if start > 0 {
		preview = "…" + preview
	}
	if end < len(line) {
		preview += "…"
	}
	return preview
}

func buildMatcher(query, mode string, caseSensitive bool) (func([]byte) int, error) {
	switch mode {
	case "text", "filename":
		needle := query
		if !caseSensitive {
			needle = strings.ToLower(needle)
		}
		target := []byte(needle)
		var lowered []byte // 每次搜尋各自建立 matcher，可安全重複使用。
		return func(value []byte) int {
			if !caseSensitive {
				lowered = tools.AppendLower(lowered[:0], value)
				value = lowered
			}
			return bytes.Index(value, target)
		}, nil
	case "regex":
		pattern := query
		if !caseSensitive {
			pattern = "(?i)" + pattern
		}
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("compile regular expression: %w", err)
		}
		return func(value []byte) int {
			location := compiled.FindIndex(value)
			if location == nil {
				return -1
			}
			return location[0]
		}, nil
	default:
		return nil, fmt.Errorf("unsupported search mode %q", mode)
	}
}

const (
	yieldLines    = 256
	yieldInterval = time.Millisecond
	// wholeFileBytes 以內的檔案一次讀完；更大的檔案分段讀取，不為它們保留大塊緩衝。
	wholeFileBytes = 256 << 10
	maxLineBytes   = 2 << 20
)

// lineSearch 是一次搜尋在各檔案之間重複使用的狀態。
type lineSearch struct {
	matcher func([]byte) int
	// wholeText 代表整份內容沒有符合時，任何一行也不會符合；正規表示式的 ^ 與 $ 不成立。
	wholeText bool
	buffer    []byte
	yielded   time.Time
}

// yield 讓其他對話與介面不必等到這次搜尋的時間片用完。每次讓出都會喚醒其他執行緒，
// 次數太多時，喚醒的成本會超過搜尋本身，因此依經過的時間決定。
func (s *lineSearch) yield() {
	if time.Since(s.yielded) >= yieldInterval {
		runtime.Gosched()
		s.yielded = time.Now()
	}
}

func (s *lineSearch) file(ctx context.Context, file *os.File, size int64, displayPath string, remaining int) ([]SearchMatch, error) {
	s.yield()
	if s.buffer == nil {
		s.buffer = make([]byte, 64<<10)
	}
	if size > 0 && size < wholeFileBytes {
		if int64(len(s.buffer)) < size {
			s.buffer = make([]byte, wholeFileBytes)
		}
		count, err := io.ReadFull(file, s.buffer[:size])
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return nil, err
		}
		content := s.buffer[:count]
		// 含有 NUL 的二進位檔由 lines 處理，讀到該行就會停止。
		if s.wholeText && bytes.IndexByte(content, 0) < 0 && s.matcher(content) < 0 {
			return nil, nil
		}
		return s.lines(ctx, wholeLines(content), displayPath, remaining)
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(s.buffer, maxLineBytes)
	matches, err := s.lines(ctx, scannedLines(scanner), displayPath, remaining)
	return matches, cmp.Or(err, scanner.Err())
}

func (s *lineSearch) lines(ctx context.Context, lines iter.Seq[[]byte], displayPath string, remaining int) ([]SearchMatch, error) {
	matches := []SearchMatch{}
	lineNumber := 0
	for line := range lines {
		if lineNumber++; lineNumber%yieldLines == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			s.yield()
		}
		if bytes.IndexByte(line, 0) >= 0 {
			return nil, nil
		}
		if column := s.matcher(line); column >= 0 {
			matches = append(matches, SearchMatch{Path: displayPath, Line: lineNumber, Column: column + 1, Preview: previewLine(line, column)})
			if len(matches) >= remaining {
				break
			}
		}
	}
	return matches, nil
}

// wholeLines 與 bufio.ScanLines 的切法相同，不含行尾的 \n 或 \r\n。
func wholeLines(content []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for line := range bytes.Lines(content) {
			line = bytes.TrimSuffix(line, []byte("\n"))
			if !yield(bytes.TrimSuffix(line, []byte("\r"))) {
				return
			}
		}
	}
}

func scannedLines(scanner *bufio.Scanner) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for scanner.Scan() {
			if !yield(scanner.Bytes()) {
				return
			}
		}
	}
}

func included(relative, name, pattern string) bool {
	if pattern == "" {
		return true
	}
	if matched, _ := filepath.Match(pattern, name); matched {
		return true
	}
	matched, _ := filepath.Match(filepath.FromSlash(pattern), filepath.FromSlash(relative))
	return matched
}

func excludedDirectorySet(extra []string) map[string]struct{} {
	result := map[string]struct{}{".git": {}, ".hg": {}, ".svn": {}, "node_modules": {}}
	for _, value := range extra {
		result[strings.ToLower(strings.TrimSpace(value))] = struct{}{}
	}
	return result
}
