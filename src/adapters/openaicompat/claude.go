package openaicompat

// Claude Messages 使用獨立編解碼；只共用連線、取消與禁止重送可見輸出的政策。
import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
)

func claudeEndpoint(base string) (string, error) {
	if strings.TrimSpace(base) == "" {
		base = "https://api.anthropic.com/v1"
	}
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid Claude base URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		u.Path = "/v1"
	}
	if !strings.HasSuffix(u.Path, "/messages") {
		u.Path += "/messages"
	}
	return u.String(), nil
}

type claudeBlock struct {
	Thinking  *string         `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	// Citations 是文字引用的搜尋結果，Caller 是上游標示的呼叫方式；兩者都只原樣送回。
	Citations json.RawMessage `json:"citations,omitempty"`
	Caller    json.RawMessage `json:"caller,omitempty"`
	// Content 是工具結果的文字、[]claudeToolReference，或搜尋結果的原始 JSON；沒有內容時為 nil。
	Content any `json:"content,omitempty"`
	// Source 用在圖片與 PDF，Title 只用在 PDF。
	Source *claudeImageSource `json:"source,omitempty"`
	Title  string             `json:"title,omitempty"`
	// Tool 只用在中途新增的工具，見 added_tools.go。
	Tool *claudeAddedTool `json:"tool,omitempty"`
	// referenced 是引用所展開的完整定義。上游把它當成前綴的一部分，因此必須計入摘要。
	referenced []map[string]any
	// CacheControl 是 prompt caching 的斷點標記，只影響計費與延遲，不屬於內容。
	CacheControl *claudeCacheControl `json:"cache_control,omitempty"`
}

type claudeToolReference struct {
	Type     string `json:"type"`
	ToolName string `json:"tool_name"`
}

type claudeCacheControl struct {
	Type string `json:"type"`
}

type claudeMessage struct {
	Role    string        `json:"role"`
	Content []claudeBlock `json:"content"`
	// OutputConfig 只用在改變思考程度的 system 訊息，見 claude_effort.go。
	OutputConfig *claudeOutputConfig `json:"output_config,omitempty"`
}

// 只保存摘要，不複製 system、工具定義與歷史內容到不透明狀態。
// 與 Claude 的 prefix binding 一致，輸出預算及串流開關不屬於前綴。
type claudePrefix struct {
	System   []claudeBlock    `json:"system"`
	Tools    []map[string]any `json:"tools"`
	Messages []claudeMessage  `json:"messages"`
}

// claudeBlockPosition 指向一個訊息內容區塊。
type claudeBlockPosition struct{ message, block int }

// claudeMaxBreakpoints 是上游每次請求接受的斷點數。
const claudeMaxBreakpoints = 4

// claudeMarkOpening 與 claudeMarkMessages 標出下一次請求會原樣重送的開頭，讓上游可以重複使用。
//
// Claude 依 tools → system → messages 的順序比對前綴，只有先前標過斷點的位置才有
// 快取可讀，而寫入比一般輸入貴，因此只標確定會重送的位置：
//   - 最後一個工具定義，以及最後一個 system 區塊；
//   - 對話的最後一個區塊。Harness 對歷史只追加、不回改，這一輪的完整請求就是下一輪
//     的開頭；
//   - 目前這個使用者要求之前的最後一個區塊。註記無法沿用時（重新啟動、過期或超過上限），
//     這裡是下一個 Run 仍然相同的位置；
//   - 移出過舊工具結果的對話，改以 boundaries 的最後一個取代 system：下一次移出時，它以前的內容仍相同。
//     剛移出的那一次還要標出前一個位置才讀得到，因此暫時取代使用者要求之前的斷點。
//
// 這裡標記 tools 與 system，並回傳還能標記的數量；messages 由 claudeMarkMessages 標記。
func claudeMarkOpening(system []claudeBlock, tools []map[string]any, boundaries []claudeBlockPosition) int {
	marker, remaining := &claudeCacheControl{Type: "ephemeral"}, claudeMaxBreakpoints
	if len(tools) > 0 {
		last := make(map[string]any, len(tools[len(tools)-1])+1)
		for key, value := range tools[len(tools)-1] {
			last[key] = value
		}
		last["cache_control"] = marker
		tools[len(tools)-1] = last
		remaining--
	}
	if len(system) > 0 && (len(boundaries) == 0 || len(tools) == 0) {
		system[len(system)-1].CacheControl = marker
		remaining--
	}
	return remaining
}

// claudeMarkMessages 依重要性標記最多 remaining 個位置。
func claudeMarkMessages(messages []claudeMessage, remaining int, turnStart claudeBlockPosition, boundaries []claudeBlockPosition, rewritten bool) {
	marker := &claudeCacheControl{Type: "ephemeral"}
	mark := func(position claudeBlockPosition) {
		// 只改變思考程度的訊息沒有區塊可標記，改標它的前一則。
		for position.message > 0 && len(messages[position.message].Content) == 0 {
			position.message--
			position.block = len(messages[position.message].Content) - 1
		}
		// 思考區塊與空白文字不接受斷點，往前找同一則訊息裡可以標記的區塊。
		for index := position.block; remaining > 0 && position.message >= 0 && index >= 0; index-- {
			block := &messages[position.message].Content[index]
			if block.Type == "thinking" || block.Type == "redacted_thinking" || (block.Type == "text" && block.Text == "") {
				continue
			}
			if block.CacheControl == nil {
				block.CacheControl = marker
				remaining--
			}
			return
		}
	}
	if last := len(messages) - 1; last >= 0 {
		mark(claudeBlockPosition{last, len(messages[last].Content) - 1})
		if last > 0 && !rewritten && len(messages[last].Content) > 0 && messages[last].Content[0].Tool != nil {
			// 上游只從斷點往前找 20 個區塊，每個新工具各占一個；另標前一則，才讀得到上一次寫入的內容。
			mark(claudeBlockPosition{last - 1, len(messages[last-1].Content) - 1})
		}
	}
	if count := len(boundaries); count > 0 {
		mark(boundaries[count-1])
		if rewritten && count > 1 {
			mark(boundaries[count-2])
		}
	}
	mark(turnStart)
}

// claudePrefixHasher 逐則累加前綴摘要。長對話的每則 assistant 訊息都要核對一次綁定，
// 每次從頭編碼會讓成本隨歷史長度平方成長。
//
// 結果等同把整個 claudePrefix 編碼後取 SHA-256：已保存的續接狀態是用那個格式計算的，
// 改變格式會讓它們全部失效。
type claudePrefixHasher struct {
	hash    hash.Hash
	header  encodedValue
	written int
	// encoded 是已併入摘要的各則訊息；內容未再變動，組成請求本文時直接沿用，不必編碼第二次。
	encoded [][]byte
	// tail 是最近一次計算摘要時的最後一則；所有訊息到齊之後才算完整。
	tail []byte
	// reuse 查詢上一步相同位置、內容相同的訊息編碼。
	reuse func(int, *claudeMessage) []byte
}

func newClaudePrefixHasher(system []claudeBlock, tools []map[string]any, previous encodedItems[claudeMessage]) (*claudePrefixHasher, error) {
	// 之後會在 system 與 tools 標記快取斷點，留給下一步比對的必須是標記前的內容。
	header, err := previous.header.encode(claudePrefix{System: slices.Clone(system), Tools: slices.Clone(tools)})
	if err != nil {
		return nil, err
	}
	value := &claudePrefixHasher{hash: sha256.New(), header: header, reuse: previous.matcher(sameClaudeMessage)}
	// 空的 messages 固定編碼成 "messages":null}，保留到冒號為止再接上實際內容。
	_, _ = value.hash.Write(bytes.TrimSuffix(header.data, []byte("null}")))
	return value, nil
}

// sum 回傳涵蓋 messages 全部內容的摘要。最後一則可能還會合併後續區塊，
// 因此只寫進複本，不併入累加狀態。呼叫之間不可改動較早的訊息。
func (h *claudePrefixHasher) sum(messages []claudeMessage) (string, error) {
	if len(messages) == 0 {
		return h.finish(h.hash, "null}")
	}
	for ; h.written < len(messages)-1; h.written++ {
		encoded, err := h.write(h.hash, h.written, &messages[h.written])
		if err != nil {
			return "", err
		}
		h.encoded = append(h.encoded, encoded)
	}
	cloned, err := cloneHash(h.hash)
	if err != nil {
		return "", err
	}
	if h.tail, err = h.write(cloned, len(messages)-1, &messages[len(messages)-1]); err != nil {
		return "", err
	}
	_, _ = io.WriteString(cloned, "]}")
	return fmt.Sprintf("%x", cloned.Sum(nil)), nil
}

func (h *claudePrefixHasher) finish(state hash.Hash, suffix string) (string, error) {
	cloned, err := cloneHash(state)
	if err != nil {
		return "", err
	}
	_, _ = io.WriteString(cloned, suffix)
	return fmt.Sprintf("%x", cloned.Sum(nil)), nil
}

// write 把一則訊息接到摘要，並回傳訊息本身的編碼。
func (h *claudePrefixHasher) write(target io.Writer, index int, message *claudeMessage) ([]byte, error) {
	encoded := h.reuse(index, message)
	if encoded == nil {
		var err error
		if encoded, err = encodeItem(message); err != nil {
			return nil, err
		}
	}
	separator := ","
	if index == 0 {
		separator = "["
	}
	_, _ = io.WriteString(target, separator)
	_, _ = target.Write(encoded)
	for _, block := range message.Content {
		if len(block.referenced) == 0 {
			continue
		}
		referenced, err := json.Marshal(block.referenced)
		if err != nil {
			return nil, err
		}
		_, _ = target.Write(referenced)
	}
	return encoded, nil
}

func cloneHash(source hash.Hash) (hash.Hash, error) {
	state, err := source.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return nil, err
	}
	target := sha256.New()
	return target, target.(encoding.BinaryUnmarshaler).UnmarshalBinary(state)
}

// claudeContinuationPrompt 是轉接層代替 Harness 補上的續接訊息，不是使用者輸入；
// 文字明確標示來源，避免模型把它當成使用者的新要求。
const claudeContinuationPrompt = "（系統自動續接，非使用者輸入）請依目前的系統指示繼續處理上述工作。"

func claudeContinuationMessage() claudeMessage {
	return claudeMessage{Role: "user", Content: []claudeBlock{{Type: "text", Text: claudeContinuationPrompt}}}
}

// claudeNeedsContinuation 判斷尾端是否為已結束的 assistant 訊息。尾端帶有
// tool_use 時下一則必須是 tool_result，補續接訊息只會把問題換成另一種協定
// 錯誤，因此不處理。
func claudeNeedsContinuation(messages []claudeMessage) bool {
	if len(messages) == 0 || messages[len(messages)-1].Role != "assistant" {
		return false
	}
	for _, block := range messages[len(messages)-1].Content {
		if block.Type == "tool_use" {
			return false
		}
	}
	return true
}

// claudeToolResult 編碼工具結果。搜尋工具取回的若是延後載入的工具，改以引用回傳，
// 由上游在這個位置展開定義。引用未宣告的工具會被拒絕（400），因此名稱必須在這次請求的
// 延後載入清單內；一個都沒有時照常送出文字。
func claudeToolResult(callID, text string, names []string, deferred map[string]map[string]any) claudeBlock {
	block := claudeBlock{Type: "tool_result", ToolUseID: callID}
	var references []claudeToolReference
	for _, name := range names {
		if definition, ok := deferred[name]; ok {
			references = append(references, claudeToolReference{Type: "tool_reference", ToolName: name})
			block.referenced = append(block.referenced, definition)
		}
	}
	if len(references) > 0 {
		block.Content = references
	} else if text != "" {
		block.Content = text
	}
	return block
}

// encodeClaudeRequest 另外回傳整份請求的前綴摘要，供收到思考簽章後綁定；
// 不必在回應結束後再把整份本文解碼一次。
func (m *Model) encodeClaudeRequest(request domain.ModelRequest, chatMessages []chatMessage, model string, streaming bool, previous encodedItems[claudeMessage]) (*requestBody, string, encodedItems[claudeMessage], error) {
	effort, err := claudeEffort(request.ThinkingMode)
	if err != nil {
		return nil, "", encodedItems[claudeMessage]{}, err
	}
	changes := m.changesThinking(model) && slices.ContainsFunc(chatMessages, func(message chatMessage) bool { return message.thinkingMode != "" })
	if changes {
		if effort, err = claudeEffort(request.BaseThinkingMode); err != nil {
			return nil, "", encodedItems[claudeMessage]{}, err
		}
	}
	var messages []claudeMessage
	var system []claudeBlock
	var tools, deferredTools []map[string]any
	deferred := map[string]map[string]any{}
	for _, tool := range request.Tools {
		definition := claudeToolDefinition(&tool)
		if tool.Deferred {
			// 尚未被引用的工具不在模型的 Context 內，也不計入前綴；排在最後，
			// 快取斷點才會落在一般工具上（延後載入的工具不接受斷點）。
			definition["defer_loading"] = true
			deferred[tool.Name] = definition
			deferredTools = append(deferredTools, definition)
			continue
		}
		tools = append(tools, definition)
	}
	searches := m.searchesWeb(request)
	if searches {
		tools = append(tools, claudeSearchDefinition())
	}
	// paused 是上游暫停的回覆；接續時原樣放在最後，不屬於這則回覆的前綴。
	var paused []claudeBlock
	if last := len(chatMessages) - 1; last >= 0 && chatMessages[last].paused != nil {
		paused, chatMessages = chatMessages[last].paused, chatMessages[:last]
	}
	var hasher *claudePrefixHasher
	turnStart, candidate := claudeBlockPosition{message: -1}, claudeBlockPosition{message: -1}
	previousUser := false
	var boundaries []claudeBlockPosition
	var toolIDs claudeToolIDs
	// added 是還沒送出的新工具：必須等整組使用者訊息結束，才能接在它們後面。
	var added []*domain.ToolDefinition
	addsTools, inlineTools := m.addsTools(model), false
	flushTools := func() {
		if len(added) > 0 {
			messages, added, inlineTools = append(messages, claudeToolAddition(added)), nil, true
		}
	}
	thread, threaded := m.threads.find(request)
	threaded = threaded && paused == nil
	// lastReply 是可能由執行緒接續的回覆，continued 是接續後第一則還沒送過的訊息。
	lastReply, continued := -1, 0
	if threaded && thread.id != "" {
		for index := range chatMessages {
			if chatMessages[index].Role == "assistant" {
				lastReply = index
			}
		}
	}
	for index, message := range chatMessages {
		text, _ := message.Content.(string)
		if message.Role == "system" || message.Role == "developer" {
			system = append(system, claudeBlock{Type: "text", Text: text})
			continue
		}
		role := message.Role
		var blocks []claudeBlock
		// 連續兩則 assistant 代表前一則是 Harness 留下的內部訊息（完成度追問、
		// 協定修復、截斷重試），當時送出的請求在它後面有一則續接訊息。這裡在
		// 相同位置補回，而且必須早於下方的前綴摘要計算，前綴才會與當時一致，
		// 思考簽章的綁定不會因此失效。
		if role == "assistant" && (text != "" || len(message.ToolCalls) > 0) {
			flushTools()
			if claudeNeedsContinuation(messages) {
				messages = append(messages, claudeContinuationMessage())
			}
		}
		state := message.Continuation
		replaysThinking := role == "assistant" && m.replaysContinuation(state, claudeContinuationProtocol, model)
		replaysWhole := role == "assistant" && m.replaysContinuation(state, claudeContentProtocol, model)
		whole, continues := false, false
		if replaysThinking || replaysWhole || index == lastReply {
			if hasher == nil {
				// 指示與工具都排在對話之前，走到這裡時已經齊全。
				if hasher, err = newClaudePrefixHasher(system, tools, previous); err != nil {
					return nil, "", encodedItems[claudeMessage]{}, err
				}
			}
			prefixHash, err := hasher.sum(messages)
			if err != nil {
				return nil, "", encodedItems[claudeMessage]{}, err
			}
			continues = index == lastReply && thread.prefix == prefixHash && thread.reply == claudeReplyDigest(text, message.ToolCalls)
			// 舊紀錄無綁定摘要、歷史重寫、壓縮或動態 system／工具變更時，
			// 不送出失效簽章。工具呼叫及結果仍照常保留，沒有重新執行。
			bound := state != nil && state.PrefixHash != "" && state.PrefixHash == prefixHash
			if bound && replaysWhole {
				if blocks, whole, err = claudeWholeReply(state, text, message.ToolCalls, &toolIDs); err != nil {
					return nil, "", encodedItems[claudeMessage]{}, err
				}
			}
			if bound && replaysThinking {
				for _, item := range state.Items {
					var thinking claudeBlock
					if err := json.Unmarshal(item, &thinking); err != nil {
						return nil, "", encodedItems[claudeMessage]{}, fmt.Errorf("invalid Claude thinking continuation: %w", err)
					}
					if thinking.Type != "thinking" && thinking.Type != "redacted_thinking" {
						return nil, "", encodedItems[claudeMessage]{}, fmt.Errorf("invalid Claude thinking continuation type")
					}
					blocks = append(blocks, thinking)
				}
			}
		}
		if whole {
			for _, call := range message.ToolCalls {
				toolIDs.call(call.ID)
			}
		} else if role == "tool" {
			role = "user"
			blocks = append(blocks, claudeToolResult(toolIDs.result(message.ToolCallID), text, request.ToolReferences[message.ToolCallID], deferred))
		} else {
			for _, image := range message.images {
				blocks = append(blocks, claudeContent(image))
			}
			if text != "" {
				blocks = append(blocks, claudeBlock{Type: "text", Text: text})
			}
			for _, call := range message.ToolCalls {
				input := call.Function.raw
				if input == nil {
					input = json.RawMessage(call.Function.Arguments)
				}
				if len(input) == 0 {
					input = json.RawMessage(`{}`)
				}
				id := toolIDs.call(call.ID)
				continues = continues && id == call.ID // 上游保存的是原本的 ID。
				blocks = append(blocks, claudeBlock{Type: "tool_use", ID: id, Name: call.Function.Name, Input: input})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		// 使用者要求可能緊接在自己的註記之後；兩者視為同一個起點。工具結果後面的
		// 註記屬於進行中的工作，不是新的起點。
		if plainUser := message.Role == "user"; plainUser {
			if !previousUser {
				candidate = claudeBlockPosition{message: -1}
				if len(messages) > 0 {
					candidate = claudeBlockPosition{len(messages) - 1, len(messages[len(messages)-1].Content) - 1}
				}
			}
			if !message.harnessNote {
				turnStart = candidate
			}
			previousUser = true
		} else {
			previousUser = false
		}
		if len(messages) > 0 && messages[len(messages)-1].Role == role {
			messages[len(messages)-1].Content = append(messages[len(messages)-1].Content, blocks...)
		} else {
			messages = append(messages, claudeMessage{Role: role, Content: blocks})
			if continues {
				continued = len(messages)
			}
		}
		if message.cacheBoundary {
			boundaries = append(boundaries, claudeBlockPosition{len(messages) - 1, len(messages[len(messages)-1].Content) - 1})
		}
		if addsTools {
			added = append(added, message.addedTools...)
		}
		if changes && message.thinkingMode != "" {
			// 緊接在註記之後，這一則回覆起就採用新的程度。
			level, err := claudeEffort(message.thinkingMode)
			if err != nil {
				return nil, "", encodedItems[claudeMessage]{}, err
			}
			messages = append(messages, claudeMessage{Role: "system", Content: []claudeBlock{}, OutputConfig: &claudeOutputConfig{Effort: level}})
		}
	}
	flushTools()
	// Claude 不接受以 assistant 訊息結尾的對話（視為 prefill，回 400）。Harness
	// 重跑一輪時只更新 system／context 指示，歷史尾端仍是上一輪的 assistant
	// 訊息，因此在這裡補一則續接訊息。
	if claudeNeedsContinuation(messages) {
		messages = append(messages, claudeContinuationMessage())
	}
	if hasher == nil {
		if hasher, err = newClaudePrefixHasher(system, tools, previous); err != nil {
			return nil, "", encodedItems[claudeMessage]{}, err
		}
	}
	prefixHash, err := hasher.sum(messages)
	if err != nil {
		return nil, "", encodedItems[claudeMessage]{}, err
	}
	if paused != nil {
		messages = append(messages, claudeMessage{Role: "assistant", Content: slices.Clone(paused)})
		if _, err = hasher.sum(messages); err != nil {
			return nil, "", encodedItems[claudeMessage]{}, err
		}
	}
	encoded := encodedItems[claudeMessage]{items: slices.Clone(messages), encoded: append(hasher.encoded, hasher.tail)[:len(messages)], header: hasher.header}
	// 必須在所有前綴摘要算完之後才標記；斷點不是內容，不可進入摘要。
	remaining := claudeMarkOpening(system, tools, boundaries)
	limit := m.Capabilities(model).MaxOutputTokens
	if limit <= 0 {
		limit = 4096
	}
	// messages 排在最前面的 max_tokens 之後，先以空陣列佔位再放入已編碼的訊息。
	payload := map[string]any{"model": model, "messages": []claudeMessage{}, "max_tokens": limit, "stream": streaming}
	if effort != "" {
		payload["output_config"] = map[string]string{"effort": effort}
	}
	fast := m.fast.active(model)
	if fast {
		payload["speed"] = claudeFastSpeed
	}
	if len(system) > 0 {
		payload["system"] = system
	}
	if len(request.Tools) > 0 {
		payload["tools"] = append(tools, deferredTools...)
		choice := strings.ToLower(strings.TrimSpace(request.ToolChoice))
		if choice == "" {
			choice = "auto"
		}
		if choice == "required" {
			choice = "any"
		}
		payload["tool_choice"] = map[string]string{"type": choice}
	}
	beta := ""
	if changes {
		beta = claudeEffortBeta
	}
	if inlineTools {
		beta = strings.TrimPrefix(beta+","+claudeInlineToolsBeta, ",")
	}
	if threaded {
		beta = strings.TrimPrefix(beta+","+claudeThreadsBeta, ",")
		payload["thread"] = map[string]string{"type": "create"}
	}
	if encoded.envelope, err = previous.envelope.encode(payload); err != nil {
		return nil, "", encodedItems[claudeMessage]{}, err
	}
	envelope := encoded.envelope.data
	var use *claudeThreadUse
	if threaded {
		use = &claudeThreadUse{claudeThread: claudeThread{prefix: prefixHash, fixed: sha256.Sum256(append([]byte(beta+"\n"), envelope...)), rebuilt: thread.rebuilt}}
		// 模型、工具、思考程度等設定改變時必須重新建立執行緒。
		use.continues = continued > 0 && continued < len(messages) && thread.fixed == use.fixed
	}
	first := 0
	if use != nil && use.continues {
		// 開頭與較早的訊息都已由上游保存，開頭的斷點在每次接續時仍然計數。
		first = continued
		turnStart, boundaries = claudeBlockPosition{message: -1}, nil
		delete(payload, "system")
		delete(payload, "tools")
		payload["thread"] = map[string]string{"type": "continue", "previous_message_id": thread.id}
		if envelope, err = json.Marshal(payload); err != nil {
			return nil, "", encodedItems[claudeMessage]{}, err
		}
	}
	claudeMarkMessages(messages[first:], remaining, turnStart, boundaries, request.HistoryRewritten)
	parts := make([][][]byte, len(messages))
	for index := first; index < len(messages); index++ {
		marked := claudeBreakpointIndex(messages[index])
		if marked < 0 {
			parts[index] = encoded.encoded[index : index+1]
			continue
		}
		if parts[index], err = claudeMarkedParts(&messages[index], marked, encoded.encoded[index]); err != nil {
			return nil, "", encodedItems[claudeMessage]{}, err
		}
		// 留給下一步比對的複本不含斷點標記。
		content := slices.Clone(messages[index].Content)
		for block := range content {
			content[block].CacheControl = nil
		}
		encoded.items[index].Content = content
	}
	placeholder := itemPlaceholder("messages")
	body, err := spliceItems(envelope, bytes.Index(envelope, placeholder), placeholder, len(parts)-first, func(index int) [][]byte { return parts[first+index] })
	if err == nil {
		body.fast, body.beta, body.thread, body.searches = fast, beta, use, searches
	}
	return body, prefixHash, encoded, err
}

var claudeBreakpointField = []byte(`,"cache_control":{"type":"ephemeral"}`)

// claudeBreakpointIndex 回傳第一個帶有快取斷點的區塊，沒有時為 -1。
func claudeBreakpointIndex(message claudeMessage) int {
	return slices.IndexFunc(message.Content, func(block claudeBlock) bool { return block.CacheControl != nil })
}

// claudeMarkedParts 回傳帶斷點的訊息在請求本文中的內容。斷點通常落在最後一個區塊，而 cache_control 是
// 區塊的最後一個欄位，可以直接插在結尾的 }]} 之前；落在其他區塊時重新編碼。
func claudeMarkedParts(message *claudeMessage, marked int, encoded []byte) ([][]byte, error) {
	if end := len(encoded) - len("}]}"); marked == len(message.Content)-1 && end > 0 {
		return [][]byte{encoded[:end], claudeBreakpointField, encoded[end:]}, nil
	}
	whole, err := encodeItem(message)
	return [][]byte{whole}, err
}

type claudeUsage struct {
	Input      *int `json:"input_tokens"`
	Output     *int `json:"output_tokens"`
	CacheRead  *int `json:"cache_read_input_tokens"`
	CacheWrite *int `json:"cache_creation_input_tokens"`
	// Speed 是上游實際採用的速度。
	Speed string `json:"speed"`
	// ServerTools 是上游執行並另外計費的工具次數。
	ServerTools *struct {
		WebSearches int `json:"web_search_requests"`
	} `json:"server_tool_use"`
}
type claudeResponse struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Model      string            `json:"model"`
	Content    []json.RawMessage `json:"content"`
	StopReason string            `json:"stop_reason"`
	// StopDetails 只在拒答時有內容。
	StopDetails *domain.ModelRefusal `json:"stop_details"`
	Usage       claudeUsage          `json:"usage"`
}

// decodeClaude 解讀一則回覆。reply 是接續前已收到的部分，完成後包含全部；exact 見 newClaudeContinuation。
func decodeClaude(reader io.Reader, streaming, exact bool, model, requestID string, reply *claudeReply, sink ports.ModelEventSink) (domain.ModelResponse, error) {
	result := domain.ModelResponse{Model: model, ProviderRequestID: requestID}
	emit := func(event domain.ModelEvent) error {
		if sink != nil {
			return sink(event)
		}
		return nil
	}
	var content strings.Builder
	var reasoning strings.Builder
	content.WriteString(reply.content)
	reasoning.WriteString(reply.reasoning)
	blocks := slices.Clone(reply.blocks)
	var addCall func(claudeBlock) error
	var input, output, cacheRead, cacheWrite, searches int
	fast := false
	usage := func(value claudeUsage) {
		if value.Speed != "" {
			fast = value.Speed == claudeFastSpeed
		}
		if value.Input != nil {
			input = *value.Input
		}
		if value.Output != nil {
			output = *value.Output
		}
		if value.CacheRead != nil {
			cacheRead = *value.CacheRead
		}
		if value.CacheWrite != nil {
			cacheWrite = *value.CacheWrite
		}
		if value.ServerTools != nil {
			searches = value.ServerTools.WebSearches
		}
		result.Usage = reply.usage
		result.Usage.Add(domain.Usage{InputTokens: input + cacheRead + cacheWrite, OutputTokens: output, TotalTokens: input + cacheRead + cacheWrite + output, CacheReadTokens: cacheRead, CacheWriteTokens: cacheWrite, Fast: fast, WebSearches: searches})
		if searched := slices.ContainsFunc(blocks, func(block claudeBlock) bool { return block.Type == "server_tool_use" }); searched && reply.prompt != result.Usage.InputTokens {
			result.Usage.RequestTokens = reply.prompt
		}
	}
	// write 把上游文字以外的內容（編號、來源與段落間隔）加進回覆。
	write := func(text string) error {
		if text == "" {
			return nil
		}
		content.WriteString(text)
		return emit(domain.ModelEvent{Type: domain.ModelEventTextDelta, Delta: text})
	}
	// startText 讓搜尋前後的文字分段。
	startText := func() error {
		if last := len(blocks) - 1; last >= 0 && blocks[last].Type == "web_search_tool_result" && content.Len() > 0 {
			return write("\n\n")
		}
		return nil
	}
	// finishBlock 收下一個完整的區塊。
	finishBlock := func(block claudeBlock) error {
		blocks = append(blocks, block)
		switch block.Type {
		case "text":
			return write(reply.sources.cite(block.Citations))
		case "server_tool_use":
			return emit(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: "正在搜尋網路：" + claudeSearchQuery(block)})
		case "web_search_tool_result":
			if code := claudeSearchFailure(block); code != "" {
				return emit(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: "網路搜尋沒有成功（" + code + "）"})
			}
		}
		return nil
	}
	finish := func() (domain.ModelResponse, error) {
		if result.StopReason == claudePaused {
			if !reply.last {
				reply.blocks, reply.content, reply.reasoning, reply.usage = blocks, content.String(), reasoning.String(), result.Usage
				return result, nil
			}
			result.StopReason = "end_turn"
		}
		truncated := result.StopReason == "max_tokens" || result.StopReason == "model_context_window_exceeded"
		complete := result.StopReason == "end_turn" || result.StopReason == "stop_sequence" || result.StopReason == "tool_use"
		// 等訊息終態再驗證內容，避免把 token 截斷誤判為 JSON／簽章錯誤。
		for _, block := range blocks {
			if block.Type == "tool_use" && result.StopReason == "tool_use" {
				if err := addCall(block); errors.Is(err, io.ErrUnexpectedEOF) {
					// 參數沒有寫完：整批都不執行，交給 Harness 要求模型重新產生。
					result.StopReason, result.ToolCalls, complete = "tool_arguments_incomplete", nil, false
					break
				} else if err != nil {
					return domain.ModelResponse{}, err
				}
			} else if (block.Type == "thinking" || block.Type == "redacted_thinking") && !truncated && result.StopReason != "refusal" {
				if block.Type == "thinking" && (block.Thinking == nil || block.Signature == "") {
					return domain.ModelResponse{}, fmt.Errorf("Claude thinking block missing signature or text field")
				}
				if block.Type == "redacted_thinking" && block.Data == "" {
					return domain.ModelResponse{}, fmt.Errorf("Claude redacted thinking block missing data")
				}
			}
		}
		if result.StopReason != "tool_use" {
			result.ToolCalls = nil
		}
		switch result.StopReason {
		case "tool_arguments_incomplete":
		case "end_turn", "stop_sequence":
			result.StopReason = "stop"
		case "tool_use":
			if len(result.ToolCalls) == 0 {
				return domain.ModelResponse{}, fmt.Errorf("Claude tool_use stop reason without tool calls")
			}
			result.StopReason = "tool_calls"
		case "max_tokens", "model_context_window_exceeded":
			result.StopReason = "length"
			result.ToolCalls = nil
		case "refusal":
			// 拒答可能發生在輸出途中，已收到的片段並不完整，依官方規則不採用。
			result.ToolCalls = nil
			content.Reset()
			if result.Refusal == nil {
				result.Refusal = &domain.ModelRefusal{}
			}
		default:
			return domain.ModelResponse{}, fmt.Errorf("Claude returned unsupported or missing stop reason %q", result.StopReason)
		}
		if result.StopReason != "refusal" {
			if err := write(reply.sources.list()); err != nil {
				return domain.ModelResponse{}, err
			}
		}
		result.Content = content.String()
		result.Reasoning = reasoning.String()
		if complete {
			if settled := withoutPendingSearches(blocks); len(settled) != len(blocks) {
				blocks, reply.dropped = settled, true
			}
			var err error
			if result.Continuation, err = newClaudeContinuation(blocks, result.Content, result.ToolCalls, exact); err != nil {
				return domain.ModelResponse{}, err
			}
		}
		if truncated {
			if err := emit(domain.ModelEvent{Type: domain.ModelEventProgress, Delta: "Claude 回覆達到輸出或上下文上限，原生工具呼叫未交付執行。請檢查 Provider 的最大輸出 Tokens 與工作大小。"}); err != nil {
				return domain.ModelResponse{}, err
			}
		}
		if err := emit(domain.ModelEvent{Type: domain.ModelEventUsage, Usage: &result.Usage}); err != nil {
			return domain.ModelResponse{}, err
		}
		return result, nil
	}
	addCall = func(block claudeBlock) error {
		if block.ID == "" || block.Name == "" {
			return fmt.Errorf("Claude tool call missing identity")
		}
		for _, call := range result.ToolCalls {
			if call.ID == block.ID {
				return fmt.Errorf("duplicate Claude tool call ID")
			}
		}
		var args map[string]any
		decoder := json.NewDecoder(strings.NewReader(string(block.Input)))
		decoder.UseNumber()
		if err := decoder.Decode(&args); err != nil {
			return fmt.Errorf("invalid Claude tool input: %w", err)
		}
		if args == nil {
			return fmt.Errorf("Claude tool input must be an object")
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			return fmt.Errorf("trailing Claude tool input")
		}
		result.ToolCalls = append(result.ToolCalls, domain.ToolCall{ID: block.ID, Name: block.Name, Arguments: args})
		return nil
	}
	if !streaming {
		data, err := io.ReadAll(io.LimitReader(reader, 16*1024*1024+1))
		if err != nil {
			return domain.ModelResponse{}, err
		}
		if len(data) > 16*1024*1024 {
			return domain.ModelResponse{}, fmt.Errorf("Claude response too large")
		}
		var response claudeResponse
		if err := json.Unmarshal(data, &response); err != nil {
			return domain.ModelResponse{}, err
		}
		if response.Type != "message" {
			return domain.ModelResponse{}, fmt.Errorf("invalid Claude response type")
		}
		result.Model, reply.id = firstText(response.Model, model), response.ID
		result.StopReason, result.Refusal = response.StopReason, response.StopDetails
		usage(response.Usage)
		for _, data := range response.Content {
			block, err := parseClaudeBlock(data)
			if err != nil {
				return domain.ModelResponse{}, err
			}
			switch block.Type {
			case "thinking", "redacted_thinking":
				delta := ""
				if block.Thinking != nil {
					delta = *block.Thinking
				}
				reasoning.WriteString(delta)
				if err := emit(domain.ModelEvent{Type: domain.ModelEventThinkingDelta, Delta: delta}); err != nil {
					return domain.ModelResponse{}, err
				}
			case "text":
				if err := errors.Join(startText(), write(block.Text)); err != nil {
					return domain.ModelResponse{}, err
				}
			case "tool_use", "server_tool_use", "web_search_tool_result":
			default:
				return domain.ModelResponse{}, fmt.Errorf("unsupported Claude content block %q", block.Type)
			}
			if err := finishBlock(block); err != nil {
				return domain.ModelResponse{}, err
			}
		}
		return finish()
	}
	var block claudeBlock
	var arguments strings.Builder
	var thinkingText, signature strings.Builder
	var citations []json.RawMessage
	active, index, started, stopped, textStart := false, -1, false, false, 0
	closeBlock := func() error {
		active = false
		if block.Type == "thinking" {
			value := thinkingText.String()
			block.Thinking = &value
			block.Signature = signature.String()
		}
		if (block.Type == "tool_use" || block.Type == "server_tool_use") && arguments.Len() > 0 {
			block.Input = json.RawMessage(arguments.String())
		}
		if block.Type == "text" {
			block.Text = content.String()[textStart:]
			if len(citations) > 0 {
				block.Citations, _ = json.Marshal(citations)
			}
		}
		return finishBlock(block)
	}
	consume := func(data []byte) error {
		var event struct {
			Type    string         `json:"type"`
			Index   int            `json:"index"`
			Message claudeResponse `json:"message"`
			// Block 只在區塊開始時才有，保留原始 JSON 供搜尋結果使用。
			Block json.RawMessage `json:"content_block"`
			Usage claudeUsage     `json:"usage"`
			Delta struct {
				Citation  json.RawMessage      `json:"citation"`
				Thinking  string               `json:"thinking"`
				Signature string               `json:"signature"`
				Type      string               `json:"type"`
				Text      string               `json:"text"`
				JSON      string               `json:"partial_json"`
				Stop      string               `json:"stop_reason"`
				Details   *domain.ModelRefusal `json:"stop_details"`
			} `json:"delta"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return providerStreamDecodeError("Claude stream", err, requestID, "")
		}
		if event.Type == "error" {
			return &ProviderError{Operation: "Claude stream", Code: event.Error.Type, Message: event.Error.Message, RequestID: requestID, Retryable: event.Error.Type == "overloaded_error" || event.Error.Type == "api_error" || event.Error.Type == "timeout_error" || event.Error.Type == "rate_limit_error"}
		}
		if event.Type == "ping" {
			return nil
		}
		if event.Type == "message_start" {
			if started {
				return fmt.Errorf("duplicate Claude message_start")
			}
			started = true
			usage(event.Message.Usage)
			if reply.prompt == 0 {
				reply.prompt = input + cacheRead + cacheWrite
			}
			result.Model, reply.id = firstText(event.Message.Model, model), event.Message.ID
			return nil
		}
		if !started {
			return fmt.Errorf("Claude stream missing message_start")
		}
		switch event.Type {
		case "content_block_start":
			if active || event.Index != index+1 {
				return fmt.Errorf("invalid Claude block sequence")
			}
			index = event.Index
			active = true
			var err error
			if block, err = parseClaudeBlock(event.Block); err != nil {
				return providerStreamDecodeError("Claude stream", err, requestID, "")
			}
			citations = nil
			arguments.Reset()
			thinkingText.Reset()
			signature.Reset()
			if block.Type == "thinking" || block.Type == "redacted_thinking" {
				if block.Thinking != nil {
					thinkingText.WriteString(*block.Thinking)
					reasoning.WriteString(*block.Thinking)
				}
				signature.WriteString(block.Signature)
				return emit(domain.ModelEvent{Type: domain.ModelEventThinkingDelta, Delta: thinkingText.String()})
			}
			if block.Type == "tool_use" {
				return emit(domain.ModelEvent{Type: domain.ModelEventToolCallDelta, ToolCall: &domain.ToolCallDelta{Index: index, ID: block.ID, Name: block.Name}})
			}
			if block.Type == "server_tool_use" || block.Type == "web_search_tool_result" {
				return nil
			}
			if block.Type != "text" {
				return fmt.Errorf("unsupported Claude content block %q", block.Type)
			}
			if err := startText(); err != nil {
				return err
			}
			textStart = content.Len()
			content.WriteString(block.Text)
			if block.Text != "" {
				return emit(domain.ModelEvent{Type: domain.ModelEventTextDelta, Delta: block.Text})
			}
		case "content_block_delta":
			if !active || event.Index != index {
				return fmt.Errorf("Claude delta without active block")
			}
			switch {
			case block.Type == "thinking" && event.Delta.Type == "thinking_delta":
				if thinkingText.Len()+len(event.Delta.Thinking) > 16*1024*1024 {
					return fmt.Errorf("Claude thinking text too large")
				}
				thinkingText.WriteString(event.Delta.Thinking)
				reasoning.WriteString(event.Delta.Thinking)
				return emit(domain.ModelEvent{Type: domain.ModelEventThinkingDelta, Delta: event.Delta.Thinking})
			case block.Type == "thinking" && event.Delta.Type == "signature_delta":
				if signature.Len()+len(event.Delta.Signature) > 16*1024*1024 {
					return fmt.Errorf("Claude thinking signature too large")
				}
				signature.WriteString(event.Delta.Signature)
				return nil
			case block.Type == "text" && event.Delta.Type == "text_delta":
				content.WriteString(event.Delta.Text)
				return emit(domain.ModelEvent{Type: domain.ModelEventTextDelta, Delta: event.Delta.Text})
			case block.Type == "text" && event.Delta.Type == "citations_delta":
				citations = append(citations, event.Delta.Citation)
				return nil
			case (block.Type == "tool_use" || block.Type == "server_tool_use") && event.Delta.Type == "input_json_delta":
				if arguments.Len()+len(event.Delta.JSON) > 16*1024*1024 {
					return fmt.Errorf("Claude tool input too large")
				}
				arguments.WriteString(event.Delta.JSON)
				if block.Type == "server_tool_use" {
					return nil
				}
				return emit(domain.ModelEvent{Type: domain.ModelEventToolCallDelta, Delta: event.Delta.JSON, ToolCall: &domain.ToolCallDelta{Index: index, ID: block.ID, Name: block.Name}})
			default:
				return fmt.Errorf("invalid Claude delta type")
			}
		case "content_block_stop":
			if !active || event.Index != index {
				return fmt.Errorf("invalid Claude block stop")
			}
			return closeBlock()
		case "message_delta":
			if event.Delta.Stop != "" {
				result.StopReason, result.Refusal = event.Delta.Stop, event.Delta.Details
			}
			usage(event.Usage)
		case "message_stop":
			if active {
				// 依官方 SDK 的累積快照處理訊息終態；完整 JSON 與簽章仍由 finish 驗證。
				// 不把缺少區塊 stop 直接當成傳輸失敗，也不以 EOF 猜測訊息已完成。
				if err := closeBlock(); err != nil {
					return err
				}
			}
			stopped = true
		}
		return nil
	}
	scanner := newStreamScanner(reader)
	var event streamData
	for scanner.Scan() {
		if line := scanner.Bytes(); len(line) > 0 {
			event.add(line)
			continue
		}
		if len(event) == 0 {
			continue
		}
		if err := consume(event); err != nil {
			return domain.ModelResponse{}, err
		}
		event = event[:0]
		if stopped {
			return finish()
		}
	}
	if err := scanner.Err(); err != nil {
		return domain.ModelResponse{}, &ProviderError{Operation: "Claude stream", Message: err.Error(), RequestID: requestID, Retryable: true, Cause: err}
	}
	return domain.ModelResponse{}, &ProviderError{Operation: "Claude stream", Message: "stream ended before message_stop", Retryable: true, RequestID: requestID}
}

func (m *Model) listClaudeModels(ctx context.Context) ([]string, error) {
	u, _ := url.Parse(strings.TrimSuffix(m.endpoint, "/messages") + "/models")
	var models []string
	limits := map[string]ModelLimits{}
	seen := map[string]bool{}
	for page := 0; page < 100; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		for key, value := range m.extraHeaders {
			req.Header.Set(key, value)
		}
		if err = m.applyAuthorization(ctx, req); err != nil {
			return nil, err
		}
		response, err := m.client.Do(req)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			e, _ := providerHTTPError(response, "")
			response.Body.Close()
			return nil, e
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, maxModelCatalogBytes+1))
		response.Body.Close()
		if err != nil {
			return nil, err
		}
		if len(data) > maxModelCatalogBytes {
			return nil, fmt.Errorf("Claude model catalog too large")
		}
		var catalog struct {
			Data []struct {
				ID string `json:"id"`
				// 兩者都可能是 null；0 一律視為未提供。
				MaxInputTokens int `json:"max_input_tokens"`
				MaxTokens      int `json:"max_tokens"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err = json.Unmarshal(data, &catalog); err != nil {
			return nil, err
		}
		for _, model := range catalog.Data {
			if model.ID != "" && !seen[model.ID] {
				seen[model.ID] = true
				models = append(models, model.ID)
				if model.MaxInputTokens > 0 || model.MaxTokens > 0 {
					limits[model.ID] = ModelLimits{ContextWindow: model.MaxInputTokens, MaxOutputTokens: model.MaxTokens}
				}
			}
		}
		if !catalog.HasMore {
			// 少了這一步，Claude 會一直以「未知容量」的 12K 預算執行：每幾輪就壓縮一次，
			// 工具與流程提示也改用小視窗版本，提示快取幾乎無法沿用。
			m.replaceReportedModelLimits(limits)
			sort.Strings(models)
			return models, nil
		}
		query := u.Query()
		if catalog.LastID == "" || catalog.LastID == query.Get("after_id") {
			return nil, fmt.Errorf("Claude model catalog cursor did not advance")
		}
		query.Set("after_id", catalog.LastID)
		u.RawQuery = query.Encode()
	}
	return nil, fmt.Errorf("Claude model catalog pagination limit exceeded")
}
