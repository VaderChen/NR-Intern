// Package tokens 提供不依賴特定 Provider tokenizer 的 token 估算實作。
package tokens

import (
	"AgenticService/src/domain"
	"encoding/json"
	"math"
	"sync"
	"unicode"
)

// pdfPageTokens 是直接送出的 PDF 每頁的估算值。上游同時提供每頁的文字與畫面；Claude 的說明為文字
// 1,500～3,000、畫面最多 1,568。取上界，低估會讓請求超出模型的容量。
const pdfPageTokens = 4_500

// HeuristicCounter 以字元類別加權估算 token 數。
//
// 權重來源是常見 BPE tokenizer 的實測範圍：ASCII 文字約 4 字元 1 token；
// CJK 字元依模型不同約 0.6～1.0 token，這裡預設取上界 1.0。
// 低估會讓請求超出 Provider context window 而被拒絕，高估只會提早 compaction，
// 因此預設值刻意偏保守；需要更貼近特定模型時可覆寫個別權重。
type HeuristicCounter struct {
	CJKTokensPerRune   float64
	ASCIITokensPerRune float64
	OtherTokensPerRune float64

	// MessageOverhead 是每則訊息的角色與分隔符成本。
	MessageOverhead int
	// ToolCallOverhead 是每個 tool call 的結構成本，不含名稱與參數本身。
	ToolCallOverhead int
	// ToolDefinitionOverhead 是每個工具定義的結構成本，不含 schema 內容。
	ToolDefinitionOverhead int
}

func NewHeuristicCounter() *HeuristicCounter {
	return &HeuristicCounter{
		CJKTokensPerRune:       1.0,
		ASCIITokensPerRune:     0.25,
		OtherTokensPerRune:     0.5,
		MessageOverhead:        4,
		ToolCallOverhead:       10,
		ToolDefinitionOverhead: 8,
	}
}

func (c *HeuristicCounter) normalized() HeuristicCounter {
	value := HeuristicCounter{}
	if c != nil {
		value = *c
	}
	defaults := HeuristicCounter{
		CJKTokensPerRune:       1.0,
		ASCIITokensPerRune:     0.25,
		OtherTokensPerRune:     0.5,
		MessageOverhead:        4,
		ToolCallOverhead:       10,
		ToolDefinitionOverhead: 8,
	}
	if value.CJKTokensPerRune <= 0 {
		value.CJKTokensPerRune = defaults.CJKTokensPerRune
	}
	if value.ASCIITokensPerRune <= 0 {
		value.ASCIITokensPerRune = defaults.ASCIITokensPerRune
	}
	if value.OtherTokensPerRune <= 0 {
		value.OtherTokensPerRune = defaults.OtherTokensPerRune
	}
	if value.MessageOverhead < 0 {
		value.MessageOverhead = defaults.MessageOverhead
	}
	if value.ToolCallOverhead < 0 {
		value.ToolCallOverhead = defaults.ToolCallOverhead
	}
	if value.ToolDefinitionOverhead < 0 {
		value.ToolDefinitionOverhead = defaults.ToolDefinitionOverhead
	}
	return value
}

func (c *HeuristicCounter) EstimateText(text string) int {
	return int(math.Ceil(c.normalized().weight(text)))
}

func (c *HeuristicCounter) EstimateMessages(messages []domain.Message) int {
	config := c.normalized()
	total, exact := 0.0, config.exact()
	for index := range messages {
		message := &messages[index]
		total += float64(config.MessageOverhead)
		// 不透明加密狀態仍有傳輸／上下文成本，不能繞過長任務壓縮預算。
		total += float64(message.Continuation.Bytes()) / 4
		for _, image := range message.Images {
			if image.PDF() {
				total += float64(max(1, image.Pages) * pdfPageTokens)
				continue
			}
			// 視覺模型以固定大小的區塊計算；Claude 為 28×28，其他服務也在相近範圍。
			total += float64(max(1, (image.Width+27)/28) * max(1, (image.Height+27)/28))
		}
		if exact {
			size := MeasureMessage(message)
			total += float64(config.ToolCallOverhead * len(message.ToolCalls))
			total += config.sizeWeight(size.Content.Plus(size.Labels).Plus(size.Calls).Plus(size.EmptyArguments))
			continue
		}
		total += config.weight(message.Content)
		total += config.weight(message.Role)
		total += config.weight(message.ToolName)
		for _, call := range message.ToolCalls {
			total += float64(config.ToolCallOverhead)
			total += config.weight(call.Name)
			total += config.sizeWeight(measureArguments(call))
		}
	}
	return int(math.Ceil(total))
}

func (c *HeuristicCounter) EstimateTools(definitions []domain.ToolDefinition) int {
	config := c.normalized()
	total := 0.0
	for _, definition := range definitions {
		total += float64(config.ToolDefinitionOverhead)
		total += config.weight(definition.Name)
		total += config.weight(definition.Description)
		total += config.schemaWeight(definition)
	}
	return int(math.Ceil(total))
}

// schemaWeights 記住工具 schema 的估算結果。工具目錄每一步都會估算兩次，內容卻幾乎不變；
// ContractID 是完整定義的摘要，內容不同就不會沿用。沒有 ContractID 的定義照常計算。
var schemaWeights struct {
	sync.Mutex
	values map[schemaWeightKey]float64
}

type schemaWeightKey struct {
	contract          string
	cjk, ascii, other float64
}

const maxSchemaWeights = 1_024

func (c HeuristicCounter) schemaWeight(definition domain.ToolDefinition) float64 {
	key := schemaWeightKey{definition.ContractID, c.CJKTokensPerRune, c.ASCIITokensPerRune, c.OtherTokensPerRune}
	if key.contract != "" {
		schemaWeights.Lock()
		value, known := schemaWeights.values[key]
		schemaWeights.Unlock()
		if known {
			return value
		}
	}
	encoded, err := json.Marshal(definition.InputSchema)
	if err != nil {
		return 0
	}
	value := c.weight(string(encoded))
	if key.contract != "" {
		schemaWeights.Lock()
		if schemaWeights.values == nil || len(schemaWeights.values) >= maxSchemaWeights {
			schemaWeights.values = map[schemaWeightKey]float64{}
		}
		schemaWeights.values[key] = value
		schemaWeights.Unlock()
	}
	return value
}

// weight 逐字累加權重。每一輪都會重新估算整段歷史，因此權重能以二進位精確表示時
// （預設值 1、0.25、0.5 都是）改成先分類計數再相乘：這種權重不論怎麼加總都沒有捨入，
// 結果逐位元相同。其他自訂權重維持原本的累加次序。
func (c HeuristicCounter) weight(text string) float64 {
	if !c.exact() {
		total := 0.0
		for _, value := range text {
			switch {
			case isCJK(value):
				total += c.CJKTokensPerRune
			case value < unicode.MaxASCII:
				total += c.ASCIITokensPerRune
			default:
				total += c.OtherTokensPerRune
			}
		}
		return total
	}
	return c.sizeWeight(measureText(text, false))
}

func (c HeuristicCounter) sizeWeight(size domain.TextSize) float64 {
	return float64(size.ASCII)*c.ASCIITokensPerRune + float64(size.CJK)*c.CJKTokensPerRune + float64(size.Other)*c.OtherTokensPerRune
}

func (c HeuristicCounter) exact() bool {
	return exactWeight(c.CJKTokensPerRune) && exactWeight(c.ASCIITokensPerRune) && exactWeight(c.OtherTokensPerRune)
}

// exactWeight 判斷權重是否為 1/256 的整數倍且大小合理；加總數十億個字元仍可精確表示。
func exactWeight(value float64) bool {
	return value <= 1_024 && value*256 == math.Trunc(value*256)
}

// isCJK 涵蓋中日韓文字與全形標點；這些字元在主流 tokenizer 中
// 幾乎都是每字一個以上的 token，不能套用 ASCII 的 4 字元比例。
func isCJK(value rune) bool {
	switch {
	case value >= 0x2E80 && value <= 0x9FFF: // 部首補充～CJK 統一表意文字
		return true
	case value >= 0xA960 && value <= 0xA97F: // 諺文字母擴充 A
		return true
	case value >= 0xAC00 && value <= 0xD7FF: // 諺文音節
		return true
	case value >= 0xF900 && value <= 0xFAFF: // CJK 相容表意文字
		return true
	case value >= 0xFE30 && value <= 0xFE4F: // CJK 相容形式
		return true
	case value >= 0xFF00 && value <= 0xFF60: // 全形 ASCII 變體與標點
		return true
	case value >= 0xFFE0 && value <= 0xFFE6: // 全形貨幣與符號
		return true
	case value >= 0x20000 && value <= 0x3FFFF: // CJK 擴充 B 以後
		return true
	default:
		return false
	}
}
