package files

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/internal/toolutil"
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

type ReadTool struct {
	MaxOutputBytes int
}

func NewReadTool(maxOutputBytes int) *ReadTool {
	if maxOutputBytes <= 0 {
		maxOutputBytes = 512 * 1024
	}
	return &ReadTool{MaxOutputBytes: maxOutputBytes}
}

func (t *ReadTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:         "file_read",
		Label:        "讀取檔案",
		Version:      "1.1.0",
		Category:     "files",
		Description:  "讀取 Project／Session Sandbox 內的文字檔，可指定起訖行。每行為「行號、Tab、內容」，行號與 Tab 不屬於檔案。大型檔案應用 start_line/end_line 分段讀取需要的區域，不應一次讀完整檔案；行為不依賴作業系統 shell。PNG、JPEG、GIF、WebP 圖片會附上畫面供直接檢視。",
		Platforms:    []string{"darwin", "linux", "windows"},
		Capabilities: []string{"read", "line-range", "image", "workspace-sandbox"},
		ReadOnly:     true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":       map[string]any{"type": "string", "description": "Sandbox 內的相對或絕對檔案路徑"},
				"start_line": map[string]any{"type": "integer", "minimum": 1, "default": 1, "description": "起始行號（從 1 起算，包含此行）"},
				"end_line": map[string]any{"type": "integer", "minimum": 1,
					"description": "結束行號，**絕對行號、不是行數**，且包含此行。要讀第 400 行起的 170 行，填 start_line=400、end_line=569。省略表示讀到輸出上限"},
			},
			"required": []string{"path"},
		},
	}
}

func (t *ReadTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	requested := toolutil.String(invocation.Call.Arguments, "path")
	if requested == "" {
		return fileFailure(invocation.Call, "path is required"), nil
	}
	sandboxRoots := invocation.SandboxRoots()
	path, err := toolutil.ResolvePathInRoots(sandboxRoots, requested, true)
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}
	if !info.Mode().IsRegular() {
		return fileFailure(invocation.Call, "path is not a regular file"), nil
	}
	file, err := os.Open(path)
	if err != nil {
		return fileFailure(invocation.Call, err.Error()), nil
	}
	defer file.Close()

	startLine := toolutil.Int(invocation.Call.Arguments, "start_line", 1, 1, 10_000_000)
	endLine := toolutil.Int(invocation.Call.Arguments, "end_line", 0, 0, 10_000_000)
	if endLine > 0 && endLine < startLine {
		// 訊息要說出收到什麼、正確的意思是什麼、以及這次該怎麼填。
		// 只說「不合法」的話，模型只能猜著重試——實測連續三次都把 end_line
		// 當成「要讀幾行」，每次都要先失敗一輪。
		return fileFailure(invocation.Call, fmt.Sprintf(
			"end_line (%d) must be greater than or equal to start_line (%d). "+
				"end_line 是絕對行號，不是要讀的行數；若想從第 %d 行起讀 %d 行，請用 end_line=%d",
			endLine, startLine, startLine, endLine, startLine+endLine-1)), nil
	}
	var output strings.Builder
	buffer := make([]byte, min(max(info.Size()+1, 8*1024), 64*1024))
	if count, _ := file.ReadAt(buffer[:8000], 0); bytes.IndexByte(buffer[:count], 0) >= 0 {
		if strings.HasPrefix(http.DetectContentType(buffer[:count]), "image/") {
			return readImage(invocation.Call, file, info.Size(), toolutil.DisplayPathInRoots(sandboxRoots, path)), nil
		}
		return fileFailure(invocation.Call, "這是二進位檔案，無法以文字讀取。PDF 與 Office 文件請改用 document_inspect／document_read；其他格式請用適合的工具處理。"), nil
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(buffer, 8*1024*1024)
	if startLine == 1 && endLine == 0 {
		output.Grow(int(min(info.Size()+info.Size()/8, int64(t.MaxOutputBytes))))
	}
	shortened := 0
	lineNumber := 0
	lastLine := 0
	truncated := false
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return domain.ToolExecution{}, err
		}
		lineNumber++
		if lineNumber < startLine {
			continue
		}
		if endLine > 0 && lineNumber > endLine {
			break
		}
		// 「行號、Tab、內容」。讀過的檔案會留在對話歷史中反覆送出，行號不補空白。
		line, number := scanner.Bytes(), strconv.Itoa(lineNumber)
		if available := t.MaxOutputBytes - output.Len() - len(number) - 2; len(line) > available {
			truncated = true
			if output.Len() > 0 || available <= 0 {
				break
			}
			// 單獨一行就超過上限時送出開頭；只說「從這一行繼續」會永遠讀不到內容。
			for available > 0 && !utf8.RuneStart(line[available]) {
				available--
			}
			line, shortened = line[:available], len(line)
		}
		output.WriteString(number)
		output.WriteByte('\t')
		output.Write(line)
		output.WriteByte('\n')
		lastLine = lineNumber
		if truncated {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return fileFailure(invocation.Call, fmt.Sprintf("read file: %v", err)), nil
	}
	if lastLine == 0 && !truncated {
		// 空白結果會讓模型以為讀取失敗而重試。
		if lineNumber == 0 {
			output.WriteString("[檔案是空的]\n")
		} else {
			fmt.Fprintf(&output, "[檔案只有 %d 行，start_line=%d 超過檔尾]\n", lineNumber, startLine)
		}
	}
	if shortened > 0 {
		fmt.Fprintf(&output, "[第 %d 行共 %d bytes，只顯示開頭；其餘內容請用 file_search 或 shell_exec 定位]\n", lastLine, shortened)
	}
	if truncated {
		output.WriteString(fmt.Sprintf("[output truncated; continue with start_line=%d or narrow end_line]\n", lastLine+1))
	}
	return domain.ToolExecution{
		ToolCallID: invocation.Call.ID,
		ToolName:   invocation.Call.Name,
		Content:    output.String(),
		Details: map[string]any{
			"path":       toolutil.DisplayPathInRoots(sandboxRoots, path),
			"start_line": startLine,
			"end_line":   lastLine,
			"truncated":  truncated,
		},
	}, nil
}

const maxImageBytes = 20 << 20

// readImage 交回圖片原始內容；縮小、保存與附給模型由 Harness 處理。
func readImage(call domain.ToolCall, file *os.File, size int64, path string) domain.ToolExecution {
	if size > maxImageBytes {
		return fileFailure(call, fmt.Sprintf("圖片有 %d bytes，超過 %d bytes；請先縮小或裁切。", size, maxImageBytes))
	}
	data := make([]byte, size)
	if _, err := file.ReadAt(data, 0); err != nil && err != io.EOF {
		return fileFailure(call, fmt.Sprintf("read file: %v", err))
	}
	return domain.ToolExecution{
		ToolCallID: call.ID, ToolName: call.Name, Images: [][]byte{data},
		Content: fmt.Sprintf("圖片檔 %s，%d bytes。", path, size),
		Details: map[string]any{"path": path, "image": true},
	}
}

func fileFailure(call domain.ToolCall, message string) domain.ToolExecution {
	return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: strings.TrimSpace(message), IsError: true}
}
