package openaicompat

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// claudeToolIDs 把一份請求中的工具呼叫 ID 轉成 Claude 接受的形式：只含英數字、底線與連字號，而且整段對話不重複。
// 有些模型每一輪都從同樣的 ID 重新開始，或在 ID 裡放入「.」「:」；同一個對話改用 Claude 時，原樣送出會被拒收。
// 只在這裡轉換，紀錄與送往其他上游的內容維持原樣。結果只取決於 ID 與先後順序，因此不影響快取前綴。
type claudeToolIDs struct {
	used    map[string]int
	renamed map[string]string
}

func (t *claudeToolIDs) call(id string) string {
	if t.used == nil {
		t.used = map[string]int{}
	}
	t.used[id]++
	if t.used[id] == 1 && validClaudeToolID(id) {
		return id
	}
	digest := sha256.Sum256([]byte(id + "\x00" + strconv.Itoa(t.used[id])))
	if t.renamed == nil {
		t.renamed = map[string]string{}
	}
	t.renamed[id] = "toolu_" + hex.EncodeToString(digest[:12])
	return t.renamed[id]
}

// repeats 判斷原樣使用這個 ID 是否會與先前的呼叫重複，或不符合格式。
func (t *claudeToolIDs) repeats(id string) bool { return t.used[id] > 0 || !validClaudeToolID(id) }

// result 回傳結果所屬的呼叫 ID；結果緊接在呼叫之後，因此對應到最近一次轉換。
func (t *claudeToolIDs) result(id string) string {
	if renamed, ok := t.renamed[id]; ok {
		return renamed
	}
	return id
}

func validClaudeToolID(id string) bool {
	return id != "" && strings.IndexFunc(id, func(char rune) bool {
		return !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-')
	}) < 0
}
