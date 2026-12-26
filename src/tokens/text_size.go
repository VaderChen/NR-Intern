package tokens

import (
	"AgenticService/src/domain"
	"hash/maphash"
	"sync"
	"unicode"
)

const (
	// 短文字直接計算比查表快。
	minRememberedText = 256
	// 每一代的筆數；兩代合計約佔 200 KB，足夠數個長對話同時使用。
	maxRememberedSizes = 2_048
)

type textSizeKey struct {
	hash   uint64
	length int
	quoted bool // 計數的是編碼成 JSON 字串後的內容
}

// textSizes 記住長文字的計數。每一步都會以幾種方式重新計算整份歷史，內容卻不會變。
// 只保存雜湊與數量，不延長文字的存活時間；滿了就捨棄較舊的一代，仍在使用的會移到新的一代。
var textSizes struct {
	sync.Mutex
	recent, older map[textSizeKey]domain.TextSize
}

var textSizeSeed = maphash.MakeSeed()

// Runes 回傳文字的字數，結果與 utf8.RuneCountInString 相同。
func Runes(text string) int { return measureText(text, false).Runes() }

// ArgumentRunes 回傳工具參數經 json.Marshal 後的字數；無法編碼時為 0。
func ArgumentRunes(call domain.ToolCall) int { return measureArguments(call).Runes() }

func measureArguments(call domain.ToolCall) domain.TextSize {
	total := domain.TextSize{}
	if !call.VisitArguments(
		func(text string) { total = total.Plus(measureText(text, false)) },
		func(text string) { total = total.Plus(measureText(text, true)) },
	) {
		return domain.TextSize{}
	}
	return total
}

// MeasureMessage 回傳訊息各部分的字數，沿用先前記住的結果。
func MeasureMessage(message *domain.Message) domain.MessageSize {
	if size, known := message.KnownSize(); known {
		return size
	}
	size := domain.MessageSize{
		Content: measureText(message.Content, false), Reasoning: measureText(message.Reasoning, false),
		Labels: measureText(message.Role, false).Plus(measureText(message.ToolName, false)),
	}
	for _, call := range message.ToolCalls {
		size.Calls = size.Calls.Plus(measureText(call.Name, false))
		if arguments := measureArguments(call); len(call.Arguments) > 0 {
			size.Calls = size.Calls.Plus(arguments)
		} else {
			size.EmptyArguments = size.EmptyArguments.Plus(arguments)
		}
	}
	return size
}

// RememberMessage 讓之後每一步都不必重新計算這則訊息。歷史載入或替換內容後呼叫；訊息必須尚未與其他 goroutine 共用。
func RememberMessage(message *domain.Message) {
	if _, known := message.KnownSize(); !known {
		message.RememberSize(MeasureMessage(message))
	}
}

func measureText(text string, quoted bool) domain.TextSize {
	if len(text) < minRememberedText {
		return countText(text, quoted)
	}
	key := textSizeKey{maphash.String(textSizeSeed, text), len(text), quoted}
	textSizes.Lock()
	size, known := textSizes.recent[key]
	if !known {
		if size, known = textSizes.older[key]; known {
			rememberTextSize(key, size)
		}
	}
	textSizes.Unlock()
	if known {
		return size
	}
	size = countText(text, quoted)
	textSizes.Lock()
	rememberTextSize(key, size)
	textSizes.Unlock()
	return size
}

// rememberTextSize 的呼叫端必須持有鎖。
func rememberTextSize(key textSizeKey, size domain.TextSize) {
	if textSizes.recent == nil || len(textSizes.recent) >= maxRememberedSizes {
		textSizes.older, textSizes.recent = textSizes.recent, map[textSizeKey]domain.TextSize{}
	}
	textSizes.recent[key] = size
}

func countText(text string, quoted bool) domain.TextSize {
	size := domain.TextSize{}
	if quoted {
		domain.VisitJSONString(text, func(part string) { size = size.Plus(countText(part, false)) })
		return size
	}
	for _, value := range text {
		switch {
		case value >= 0x2E80 && value <= 0x9FFF: // 最常見的中日韓範圍，省去函式呼叫
			size.CJK++
		case value < unicode.MaxASCII:
			size.ASCII++
		case isCJK(value):
			size.CJK++
		default:
			size.Other++
		}
	}
	return size
}
