package harness

import (
	"AgenticService/src/domain"
	"hash/maphash"
	"slices"
	"strings"
)

// 上游只會重用與先前請求完全相同的開頭，而快取失效時不會說明原因，只是用量變貴、
// 回應變慢。這裡比對同一個對話的前後兩次請求，指出最早改變的是哪一段。

// 狀態值會出現在日誌與 turn.usage，屬於對外欄位。
const (
	// prefixFirst 沒有可比對的前一次請求（新對話、服務重新啟動或間隔過久）。
	prefixFirst = "first"
	// prefixExtended 上一次請求是這次的開頭，可以完整重用。
	prefixExtended = "extended"
	// prefixChanged 開頭有變動，從 Section 開始都要重新計算。
	prefixChanged = "changed"
)

// promptPrefixReport 不含任何提示內容，只有段落與工具名稱。
type promptPrefixReport struct {
	Status string `json:"status"`
	// Section 是最早改變的一段，依送出順序為 model、tools、system、host、
	// tool_prompt、phase、context、history。
	Section string `json:"section,omitempty"`
	// ReusedMessages 是開頭仍相同的訊息數，PreviousMessages 是上一次請求的訊息數。
	ReusedMessages   int      `json:"reused_messages"`
	PreviousMessages int      `json:"previous_messages"`
	ToolsAdded       []string `json:"tools_added,omitempty"`
	ToolsRemoved     []string `json:"tools_removed,omitempty"`
	ToolsChanged     []string `json:"tools_changed,omitempty"`
}

type promptFingerprint struct {
	model    string
	tools    []toolFingerprint
	sections [len(promptSectionNames)]uint64
	messages []uint64
}

type toolFingerprint struct{ name, contract string }

var promptSectionNames = [...]string{"system", "host", "tool_prompt", "phase", "context"}

// 摘要只在同一個程序內比對，不需要跨程序穩定，也不當成安全用途。
var promptHashSeed = maphash.MakeSeed()

func fingerprintRequest(request domain.ModelRequest) promptFingerprint {
	value := promptFingerprint{
		model:    promptModel(request.ProviderID, request.Model),
		tools:    make([]toolFingerprint, 0, len(request.Tools)),
		messages: make([]uint64, 0, len(request.History)+1),
	}
	for _, tool := range request.Tools {
		if tool.Deferred {
			continue // 只宣告的工具不在提示開頭。
		}
		value.tools = append(value.tools, toolFingerprint{name: tool.Name, contract: domain.ToolContractID(tool)})
	}
	for index, text := range [...]string{request.SystemPrompt, request.HostPrompt, request.ToolPrompt, request.PhasePrompt, request.ContextPrompt} {
		value.sections[index] = maphash.String(promptHashSeed, text)
	}
	for _, message := range request.History {
		value.messages = append(value.messages, hashMessage(message))
	}
	if request.UserPrompt != "" {
		// 這一輪的使用者訊息在下一輪會進入歷史，兩者視為同一則。
		value.messages = append(value.messages, hashMessage(domain.Message{Role: "user", Content: request.UserPrompt}))
	}
	return value
}

func promptModel(providerID, modelID string) string { return providerID + "\x00" + modelID }

func hashMessage(message domain.Message) uint64 {
	var hash maphash.Hash
	hash.SetSeed(promptHashSeed)
	write := func(value string) {
		_, _ = hash.WriteString(value)
		_ = hash.WriteByte(0)
	}
	write(strings.ToLower(message.Role))
	// 轉接層送出前會去掉使用者訊息頭尾的空白。
	write(strings.TrimSpace(message.Content))
	write(message.ToolCallID)
	for _, image := range message.Images {
		write(image.ID)
	}
	for _, tool := range message.AddedTools() {
		write(tool.Name) // 註記提供的定義不會改變。
	}
	for _, call := range message.ToolCalls {
		// 呼叫識別碼已足以代表參數，不必每一輪重新編碼。
		write(call.ID)
		write(call.Name)
	}
	return hash.Sum64()
}

// comparePromptPrefix 依送出順序找出最早的差異。
func comparePromptPrefix(previous, current promptFingerprint) promptPrefixReport {
	report := promptPrefixReport{Status: prefixChanged, PreviousMessages: len(previous.messages)}
	if previous.model != current.model {
		// 快取依模型分開，換模型後即使內容相同也無法重用。
		report.Section = "model"
		return report
	}
	if !slices.Equal(previous.tools, current.tools) {
		report.Section = "tools"
		report.ToolsAdded, report.ToolsRemoved, report.ToolsChanged = diffTools(previous.tools, current.tools)
		return report
	}
	for index, name := range promptSectionNames {
		if previous.sections[index] != current.sections[index] {
			report.Section = name
			return report
		}
	}
	for report.ReusedMessages < min(len(previous.messages), len(current.messages)) &&
		previous.messages[report.ReusedMessages] == current.messages[report.ReusedMessages] {
		report.ReusedMessages++
	}
	if report.ReusedMessages < len(previous.messages) {
		report.Section = "history"
		return report
	}
	report.Status = prefixExtended
	return report
}

// diffTools 三者皆空代表只有順序改變。
func diffTools(previous, current []toolFingerprint) (added, removed, changed []string) {
	before := make(map[string]string, len(previous))
	for _, tool := range previous {
		before[tool.name] = tool.contract
	}
	for _, tool := range current {
		contract, ok := before[tool.name]
		if !ok {
			added = append(added, tool.name)
		} else if contract != tool.contract {
			changed = append(changed, tool.name)
		}
		delete(before, tool.name)
	}
	for _, tool := range previous {
		if _, ok := before[tool.name]; ok {
			removed = append(removed, tool.name)
		}
	}
	return added, removed, changed
}
