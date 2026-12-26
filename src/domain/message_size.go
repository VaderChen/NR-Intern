package domain

// TextSize 是一段文字各類字元的數量，供估算 token。
type TextSize struct{ ASCII, CJK, Other int }

func (s TextSize) Runes() int { return s.ASCII + s.CJK + s.Other }

func (s TextSize) Plus(other TextSize) TextSize {
	return TextSize{s.ASCII + other.ASCII, s.CJK + other.CJK, s.Other + other.Other}
}

// MessageSize 是一則訊息各部分的字數，由 tokens 套件計算。
type MessageSize struct {
	Content, Reasoning TextSize
	// Calls 是工具呼叫的名稱與參數；沒有參數的呼叫送出時仍有一個空物件，另計於 EmptyArguments。
	Calls, EmptyArguments TextSize
	// Labels 是角色與工具名稱。
	Labels TextSize
}

// messageSize 附上計算時的內容：訊息會以值傳遞並替換部分欄位，核對後才能沿用。
type messageSize struct {
	MessageSize
	role, toolName, content, reasoning string
	calls                              *ToolCall
	count                              int
}

func firstCall(calls []ToolCall) *ToolCall {
	if len(calls) == 0 {
		return nil
	}
	return &calls[0]
}

// KnownSize 回傳先前記住的字數；沒有，或訊息之後換過內容時回傳 false。
//
// 內容沒有換過時字串與切片都指向相同位置，比較不必逐字進行。前提是不就地改寫 ToolCalls 內的參數，
// 這與共用儲存層解碼結果的規則相同。
func (m *Message) KnownSize() (MessageSize, bool) {
	size := m.size
	if size == nil || size.count != len(m.ToolCalls) || size.calls != firstCall(m.ToolCalls) ||
		size.content != m.Content || size.reasoning != m.Reasoning || size.role != m.Role || size.toolName != m.ToolName {
		return MessageSize{}, false
	}
	return size.MessageSize, true
}

// RememberSize 記住目前內容的字數，之後以值複製的訊息都能沿用。
func (m *Message) RememberSize(size MessageSize) {
	m.size = &messageSize{MessageSize: size, role: m.Role, toolName: m.ToolName, content: m.Content, reasoning: m.Reasoning,
		calls: firstCall(m.ToolCalls), count: len(m.ToolCalls)}
}
