// Package results 讓模型續讀同一對話中被截短的工具結果。
//
// 工具結果進入提示前會截到固定長度，完整內容只留在對話紀錄。沒有這個工具時，模型只能
// 重新執行原本的工具：查詢要再跑一次，資料可能已經改變，有副作用的命令則根本不該重跑。
package results

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/internal/toolutil"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// recentMessages 是先查的尾端範圍。續讀幾乎都針對剛取得的結果，不必解碼整份紀錄。
	recentMessages = 128
	defaultLimit   = 8_000
	minimumLimit   = 50
	maximumLimit   = 20_000
	// matchContext 是搜尋命中處前後各保留的字數。
	matchContext = 120
	maxMatches   = 20
)

type ReadTool struct {
	Messages ports.MessageReader
}

func NewReadTool(messages ports.MessageReader) *ReadTool { return &ReadTool{Messages: messages} }

func (t *ReadTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name: domain.ToolResultReadName, Label: "續讀工具結果", Version: "1.0.0", Category: "context",
		Description:  "續讀這個對話中被截短的工具結果，不會重新執行原工具。result_id 與 offset 取自截短註記；只找特定內容時用 query，會列出命中處前後文與位置。",
		Platforms:    []string{"darwin", "linux", "windows"},
		Capabilities: []string{"read", "pagination", "session-isolation"},
		ReadOnly:     true,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"result_id": map[string]any{"type": "string"},
				"offset":    map[string]any{"type": "integer", "minimum": 0, "default": 0, "description": "起始字數"},
				"limit":     map[string]any{"type": "integer", "minimum": minimumLimit, "maximum": maximumLimit, "default": defaultLimit},
				"query":     map[string]any{"type": "string", "description": "要尋找的文字，不分大小寫"},
			},
			"required": []string{"result_id"},
		},
	}
}

func (t *ReadTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	call := invocation.Call
	if t == nil || t.Messages == nil {
		return failure(call, "對話紀錄目前無法讀取。"), nil
	}
	id := toolutil.String(call.Arguments, "result_id")
	if id == "" {
		return failure(call, "需要 result_id，請使用截短註記中的值。"), nil
	}
	// 只查目前的對話；其他對話的識別碼一律視為不存在。
	reader := t.Messages
	if own := ports.TranscriptFrom(ctx); own != nil {
		reader = own
	}
	message, found, err := find(ctx, reader, invocation.Session.ID, id)
	if err != nil {
		return failure(call, "讀取對話紀錄失敗："+err.Error()), nil
	}
	if !found {
		return failure(call, fmt.Sprintf("這個對話沒有識別碼為 %q 的工具結果。", id)), nil
	}
	total := utf8.RuneCountInString(message.Content)
	offset := toolutil.Int(call.Arguments, "offset", 0, 0, 0)
	limit := toolutil.Int(call.Arguments, "limit", defaultLimit, minimumLimit, maximumLimit)
	if offset > 0 && offset >= total {
		return failure(call, fmt.Sprintf("offset 超出範圍：這份結果共 %d 字。", total)), nil
	}
	details := map[string]any{"source_result_id": id, "source_tool": message.ToolName, "total_characters": total}
	if query := toolutil.String(call.Arguments, "query"); query != "" {
		content, matched := search(message.Content, query, offset, limit)
		details["matched"] = matched
		return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: content, Details: details}, nil
	}
	start := byteOffset(message.Content, offset)
	page := message.Content[start:]
	page = page[:byteOffset(page, limit)]
	end := offset + utf8.RuneCountInString(page)
	// 位置說明放在最後，內容才會從 offset 開始，再被截短時仍能換算回原文位置。
	note := fmt.Sprintf("\n[%s 第 %d–%d 字，共 %d 字", message.ToolName, offset, end, total)
	if end < total {
		note += fmt.Sprintf("；續讀用 offset=%d]", end)
	} else {
		note += "，已到結尾]"
	}
	details["offset"], details["next_offset"] = offset, end
	return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: page + note, Details: details}, nil
}

func find(ctx context.Context, reader ports.MessageReader, sessionID, id string) (domain.Message, bool, error) {
	messages, err := reader.ListRecentMessages(ctx, sessionID, recentMessages)
	if err != nil {
		return domain.Message{}, false, err
	}
	if message, ok := match(messages, id); ok || len(messages) < recentMessages {
		return message, ok, nil
	}
	visitor, ok := reader.(ports.TranscriptVisitor)
	if !ok {
		if messages, err = reader.ListMessages(ctx, sessionID); err != nil {
			return domain.Message{}, false, err
		}
		message, found := match(messages, id)
		return message, found, nil
	}
	// 只解碼含有這個識別碼的訊息，不必為了一筆結果載入整段對話。
	var latest []domain.Message
	err = visitor.VisitMessages(ctx, sessionID, id, func(message domain.Message) error {
		if _, found := match([]domain.Message{message}, id); !found {
			return nil
		}
		latest = []domain.Message{message}
		if message.ID == id {
			return errFound
		}
		return nil
	})
	if err != nil && !errors.Is(err, errFound) {
		return domain.Message{}, false, err
	}
	message, found := match(latest, id)
	return message, found, nil
}

// errFound 讓走訪在找到識別碼完全相同的訊息後停止。
var errFound = errors.New("result found")

// match 由新到舊尋找。呼叫識別碼由上游產生，不同回合可能重複，因此以訊息識別碼優先。
func match(messages []domain.Message, id string) (domain.Message, bool) {
	fallback := -1
	for index := len(messages) - 1; index >= 0; index-- {
		message := &messages[index]
		if !strings.EqualFold(message.Role, "tool") {
			continue
		}
		if message.ID == id {
			return *message, true
		}
		if fallback < 0 && message.ToolCallID == id {
			fallback = index
		}
	}
	if fallback < 0 {
		return domain.Message{}, false
	}
	return messages[fallback], true
}

// search 列出 offset 之後的命中處。重疊的前後文合併成一段，避免同一段文字重複出現。
func search(content, query string, offset, limit int) (string, int) {
	pattern := regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
	start := byteOffset(content, offset)
	hits := pattern.FindAllStringIndex(content[start:], maxMatches+1)
	if len(hits) == 0 {
		return fmt.Sprintf("第 %d 字之後找不到「%s」。", offset, query), 0
	}
	var output strings.Builder
	matched, used, shownUntil, position, positionByte := 0, 0, start, offset, start
	next := -1
	for index, hit := range hits {
		from, to := start+hit[0], start+hit[1]
		// 位置逐段累加，不必每次從頭計算字數。
		position += utf8.RuneCountInString(content[positionByte:from])
		positionByte = from
		if index == maxMatches {
			next = position
			break
		}
		excerptStart := max(shownUntil, byteOffsetBefore(content, from, matchContext))
		excerptEnd := to + byteOffset(content[to:], matchContext)
		if excerptEnd <= shownUntil {
			matched++
			continue
		}
		excerpt := content[excerptStart:excerptEnd]
		size := utf8.RuneCountInString(excerpt)
		if matched > 0 && used+size > limit {
			next = position
			break
		}
		fmt.Fprintf(&output, "[第 %d 字] %s\n", position, excerpt)
		used += size
		shownUntil = excerptEnd
		matched++
	}
	if next >= 0 {
		fmt.Fprintf(&output, "[還有其他命中處；續找用 offset=%d]", next)
	} else {
		output.WriteString("[已列出全部命中處]")
	}
	return output.String(), matched
}

// byteOffset 回傳 value 前 count 個字的位元組長度。
func byteOffset(value string, count int) int {
	for index := range value {
		if count == 0 {
			return index
		}
		count--
	}
	return len(value)
}

func byteOffsetBefore(value string, end, count int) int {
	for ; count > 0 && end > 0; count-- {
		_, size := utf8.DecodeLastRuneInString(value[:end])
		end -= size
	}
	return end
}

func failure(call domain.ToolCall, message string) domain.ToolExecution {
	return domain.ToolExecution{ToolCallID: call.ID, ToolName: call.Name, Content: message, IsError: true}
}
