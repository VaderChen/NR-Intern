package openaicompat

import (
	"AgenticService/src/domain"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Claude 要求把每一則回覆原樣送回：思考、文字與工具呼叫的先後次序也綁定在思考簽章裡。
// 對話紀錄把文字與工具呼叫分欄保存，只能還原「思考 → 一段文字 → 工具呼叫」的次序；
// 其他情況另外保存整則回覆的內容區塊，組出請求時照原樣使用。
//
// 使用不同的協定名稱：只認得思考區塊的舊版程式會略過這種狀態，不會誤讀。
const claudeContentProtocol = "claude-content"

// newClaudeContinuation 由完整回覆的區塊建立續接狀態；沒有需要保存的內容時為 nil。
// exact 要求重送時逐字相同：參數的欄位次序或文字前後的空白與紀錄不同時，也保存整則回覆。
func newClaudeContinuation(blocks []claudeBlock, content string, calls []domain.ToolCall, exact bool) (*domain.ModelContinuation, error) {
	var kept, thinking []claudeBlock
	stage, whole := 0, false
	for _, block := range blocks {
		// 次序只能往後：思考、文字、工具呼叫；文字最多一段。
		position := 0
		switch block.Type {
		case "thinking", "redacted_thinking":
			thinking = append(thinking, block)
		case "text":
			if block.Text == "" {
				continue // 請求不接受空白的文字區塊。
			}
			position = 1
			whole = whole || stage == 1 || block.Citations != nil || exact && block.Text != strings.TrimSpace(block.Text)
		case "tool_use":
			position = 2
		default:
			whole, position = true, stage // 搜尋與結果在紀錄中沒有對應的欄位。
		}
		whole = whole || position < stage
		stage = position
		kept = append(kept, block)
	}
	encoded := encodeToolCalls(calls, true)
	if exact && !whole {
		index := 0
		for _, block := range kept {
			if block.Type != "tool_use" {
				continue
			}
			var input bytes.Buffer
			if json.Compact(&input, block.Input) != nil || index >= len(encoded) || !bytes.Equal(input.Bytes(), encoded[index].Function.raw) {
				whole = true
				break
			}
			index++
		}
	}
	state := &domain.ModelContinuation{Protocol: claudeContinuationProtocol}
	if whole {
		digest := claudeReplyDigest(content, encoded)
		state.Protocol, state.ReplyHash = claudeContentProtocol, hex.EncodeToString(digest[:])
	} else if kept = thinking; len(kept) == 0 {
		return nil, nil
	}
	size := 0
	for index := range kept {
		data, err := json.Marshal(kept[index])
		if err != nil {
			return nil, err
		}
		if size += len(data); size > maxClaudeStateBytes {
			return nil, fmt.Errorf("Claude thinking state too large")
		}
		state.Items = append(state.Items, data)
		if whole && (kept[index].Type == "text" || kept[index].Type == "tool_use") {
			state.Repeated += len(kept[index].Text) + len(kept[index].Input)
		}
	}
	return state, nil
}

const maxClaudeStateBytes = 16 * 1024 * 1024

// claudeWholeReply 還原整則回覆。文字或工具呼叫已和當時不同，或 ID 必須改寫時，whole 為 false：
// 只留下最前面的思考，文字與工具呼叫由紀錄重新組出。
func claudeWholeReply(state *domain.ModelContinuation, text string, calls []toolCall, ids *claudeToolIDs) (blocks []claudeBlock, whole bool, err error) {
	digest := claudeReplyDigest(text, calls)
	whole = state.ReplyHash == hex.EncodeToString(digest[:]) && !slices.ContainsFunc(calls, func(call toolCall) bool { return ids.repeats(call.ID) })
	for _, item := range state.Items {
		block, err := parseClaudeBlock(item)
		if err != nil {
			return nil, false, fmt.Errorf("invalid Claude content continuation: %w", err)
		}
		if !whole && block.Type != "thinking" && block.Type != "redacted_thinking" {
			break
		}
		blocks = append(blocks, block)
	}
	return blocks, whole, nil
}
