package openaicompat

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

// 本檔保留「整份編碼後取摘要」的參考算法。已保存的續接狀態是用它計算的，
// 測試以此確認逐則累加的 claudePrefixHasher 沒有改變格式。

// digest 先移除快取斷點再計算。斷點不是內容，位置也可能隨請求改變；算進去會讓
// 思考簽章的綁定失效，也會讓加入快取之前保存的摘要全部對不上。
func (p claudePrefix) digest() (string, error) {
	data, err := json.Marshal(p.withoutCacheControl())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (p claudePrefix) withoutCacheControl() claudePrefix {
	strip := func(blocks []claudeBlock) []claudeBlock {
		for index := range blocks {
			if blocks[index].CacheControl == nil {
				continue
			}
			cleaned := append([]claudeBlock(nil), blocks...)
			for position := range cleaned {
				cleaned[position].CacheControl = nil
			}
			return cleaned
		}
		return blocks
	}
	result := claudePrefix{System: strip(p.System), Tools: p.Tools, Messages: p.Messages}
	for index, tool := range p.Tools {
		if _, marked := tool["cache_control"]; !marked {
			continue
		}
		if index == 0 || &result.Tools[0] == &p.Tools[0] {
			result.Tools = append([]map[string]any(nil), p.Tools...)
		}
		cleaned := make(map[string]any, len(tool))
		for key, value := range tool {
			if key != "cache_control" {
				cleaned[key] = value
			}
		}
		result.Tools[index] = cleaned
	}
	for index, message := range p.Messages {
		if cleaned := strip(message.Content); len(cleaned) > 0 && &cleaned[0] != &message.Content[0] {
			if &result.Messages[0] == &p.Messages[0] {
				result.Messages = append([]claudeMessage(nil), p.Messages...)
			}
			result.Messages[index].Content = cleaned
		}
	}
	return result
}

func claudeRequestPrefixHash(body []byte) (string, error) {
	var prefix claudePrefix
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err := decoder.Decode(&prefix); err != nil {
		return "", err
	}
	return prefix.digest()
}
