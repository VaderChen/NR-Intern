package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tokens"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 長對話的內容大多是工具結果，而完整結果一直保存在對話紀錄中。需要壓縮時先把已經回答過的舊工作結果換成
// 一段固定的說明，騰出的空間足夠就不必產生摘要：使用者的要求、模型的回覆與呼叫參數都原樣保留，
// 不必等待摘要，也只有第一則被換掉的結果之後需要重新計算；摘要寫在固定指示裡，每次都從頭算起。
//
// 進行中的工作不採用這個方式：需要同時比較多份資料時，模型會反覆重讀剛被移除的內容，仍由摘要保留重點。
//
// 範圍寫入對話紀錄，之後的每一步與重新啟動後都得到逐字相同的歷史。

const (
	// clearableResultRunes 以下的結果換成說明省不了多少。
	clearableResultRunes = 400
	// clearedResultsGain 是清理後至少要空出的額度比例；不足時改用摘要。呼叫、參數與說明會一直留著，
	// 空出太少時，之後的每次請求都比摘要後更長，也很快又要清理。
	clearedResultsGain = 0.6
	// clearedRetainRatio 是清理時最近內容的保留比例，比摘要少：被移出的結果隨時可以重新讀取，
	// 而保留的部分每次都要重新計算。
	clearedRetainRatio = 0.25
)

// keepsResult 判斷結果是否必須留在提示裡：計畫狀態與使用者的回答是後續工作的依據，工具搜尋結果決定目錄內容。
// 專案技能另由 resultsToClear 依呼叫參數判斷。
func keepsResult(name string) bool {
	return strings.HasPrefix(name, "plan_") || name == "ask_user" || name == findToolsToolName
}

func clearableResult(message domain.Message) bool {
	return strings.EqualFold(message.Role, "tool") && message.ID != "" && !keepsResult(message.ToolName) &&
		(len(message.Images) > 0 || tokens.Runes(message.Content) > clearableResultRunes)
}

// clearedResultRules 只寫在第一則說明；長對話會累積上百則，每一則都重複會讓之後的請求變長。
const clearedResultRules = "[這是較早的工具結果，內容已移出提示；後面標示「已移出」的結果也一樣。這些呼叫都已經執行過，不必為了確認而重做。需要內容時用標示的參數呼叫 " +
	domain.ToolResultReadName + "，不要憑記憶推測；可能已經變更的檔案請重新讀取。不必向使用者提起這件事。]\n"

// clearedResult 的內容只取決於這則訊息的識別資料，重新載入後才會逐字相同；不可寫入長度，因為 Run 內保留的
// 是截短後的文字。
func clearedResult(message domain.Message, first bool) domain.Message {
	id, position := message.ID, ""
	if message.ToolName == domain.ToolResultReadName {
		// 指回原本那份結果，不要疊加成續讀的續讀。
		if source, _ := message.Metadata["source_result_id"].(string); source != "" {
			id = source
		}
		if offset := int64Value(message.Metadata["offset"]); offset > 0 {
			position = fmt.Sprintf(`,"offset":%d`, offset)
		}
	}
	rules, outcome := "", ""
	if first {
		rules = clearedResultRules
	}
	if message.IsError {
		outcome = "；這次呼叫沒有成功"
	}
	if len(message.Images) > 0 {
		outcome += "；原本附有圖片或 PDF，需要時重新讀取原檔"
	}
	message.Content = fmt.Sprintf(`%s[已移出%s：%s {"result_id":%q%s}]`, rules, outcome, domain.ToolResultReadName, id, position)
	message.Images = nil
	return message
}

// resultsToClear 列出 through 以前可以移出的結果，連同先前已移出的；added 是新增的則數。
func resultsToClear(messages []sequencedMessage, through int64) (sequences []int64, added int) {
	// 技能說明的是之後同類工作也要遵守的做法，移出後模型不會知道自己少了什麼。
	skills := map[string]bool{}
	for index := range messages {
		item := &messages[index]
		if item.Sequence > through {
			break
		}
		for _, call := range item.Message.ToolCalls {
			if readsProjectSkill(call) {
				skills[call.ID] = true
			}
		}
		if !item.Cleared && (!clearableResult(item.Message) || skills[item.Message.ToolCallID]) {
			continue
		}
		if !item.Cleared {
			added++
		}
		sequences = append(sequences, item.Sequence)
	}
	return sequences, added
}

// clearResults 就地換掉 sequences 所列的結果，並標出下一次清理仍不會改動的位置。
// 只標在使用者訊息：部分供應商只接受把快取點放在這裡。
func clearResults(messages []sequencedMessage, sequences []int64, through int64) {
	boundary, first := -1, true
	for index := range messages {
		item := &messages[index]
		if item.Sequence > through && strings.EqualFold(item.Message.Role, "tool") {
			break // 下一次清理最早會從這裡開始改動。
		}
		if strings.EqualFold(item.Message.Role, "user") {
			boundary = index
		}
		for len(sequences) > 0 && sequences[0] < item.Sequence {
			sequences = sequences[1:]
		}
		if len(sequences) == 0 || sequences[0] != item.Sequence {
			continue
		}
		if !item.Cleared {
			item.Message, item.Shaped, item.Cleared = clearedResult(item.Message, first), true, true
			tokens.RememberMessage(&item.Message)
		}
		first = false
	}
	if boundary >= 0 {
		messages[boundary].Message.CacheBoundary = true
	}
}

func clearedSequences(entry domain.SessionEntry) []int64 {
	switch values := entry.Data["result_sequences"].(type) {
	case []int64:
		return values
	case []any:
		sequences := make([]int64, 0, len(values))
		for _, value := range values {
			sequences = append(sequences, int64Value(value))
		}
		return sequences
	}
	return nil
}

// withoutClearedContent 讓儲存層略過已移出的正文；清單是累計的，只需要最近一筆紀錄。
func (m *ContextManager) withoutClearedContent(ctx context.Context, sessionID string, after int64) (context.Context, error) {
	entry, err := m.Sessions.LatestEntryOfType(ctx, sessionID, domain.SessionEntryToolResultsCleared)
	if errors.Is(err, domain.ErrNotFound) {
		return ctx, nil
	}
	if err != nil {
		return nil, err
	}
	if entry.Sequence <= after {
		return ctx, nil // 這筆紀錄不會再套用，正文仍然需要。
	}
	return ports.WithOmittedContent(ctx, clearedSequences(entry)), nil
}

// recordClearedResults 寫入移出的清單，而不是只寫範圍：判斷規則日後調整時，已移出的內容才不會改變。
//
// Run 之內與回合標記一起落盤：遺失時只會在下一次重新判斷。
func (m *ContextManager) recordClearedResults(ctx context.Context, sessionID string, through int64, sequences []int64, before, after, budget int) error {
	entry := domain.SessionEntry{
		ID: domain.NewID("entry"), SessionID: sessionID, Type: domain.SessionEntryToolResultsCleared,
		Data: map[string]any{
			"through_sequence": through, "result_sequences": sequences,
			"estimated_tokens_before": before, "estimated_tokens_after": after, "budget_tokens": budget,
		},
		CreatedAt: time.Now().UTC(),
	}
	if holdRecord(ctx, entry) {
		return nil
	}
	_, err := m.Sessions.AppendEntry(ctx, sessionID, entry)
	return err
}

// answeredThrough 回傳已經結束、而且不是最近一次的工作到哪個序號為止：之後的追問多半針對最近一次的內容，
// 因此保留它的結果。沒有回答就中斷的工作不算結束，使用者通常會要求繼續。
func answeredThrough(messages []sequencedMessage) int64 {
	asked, answers := false, 0
	for index := len(messages) - 1; index >= 0; index-- {
		message := &messages[index].Message
		if internal, _ := message.Metadata["internal"].(bool); internal {
			continue
		}
		switch {
		case strings.EqualFold(message.Role, "user"):
			asked = true
		case asked && strings.EqualFold(message.Role, "assistant") && len(message.ToolCalls) == 0 && strings.TrimSpace(message.Content) != "":
			if answers++; answers == 2 {
				return messages[index].Sequence
			}
			asked = false
		}
	}
	return 0
}

// roomAfterClearing 判斷 used 是否比 limit 少了足夠的比例；fixed 是無法騰出的部分。
func roomAfterClearing(used, fixed, limit float64) bool {
	return used <= limit-(limit-fixed)*clearedResultsGain
}
