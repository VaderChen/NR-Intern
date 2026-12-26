package harness

import (
	"AgenticService/src/domain"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// 上游的提示快取只比對位元組完全相同的開頭。每一輪都會變的內容（計畫進度、回憶、
// 完成度追問）若排在對話歷史之前，整段歷史就永遠無法命中。因此這些內容改用
// 「註記」附在對話時間軸上：只追加、不回改，上一輪送出的請求會是下一輪的開頭。
//
// 註記不寫進 transcript（另存於對話目錄，見 conversation_state.go），也不會出現在使用者的對話裡。同一個對話的下一個
// Run 會沿用原位置的註記：直接移除會讓上一個 Run 的內容全部無法命中快取。

const (
	noteAttachments  = "attachments"
	noteRecall       = "recall"
	notePlan         = "plan"
	notePlanDetail   = "plan_detail"
	notePlanProgress = "plan_progress"
	notePlanRules    = "plan_rules"
	notePlanStep     = "plan_step"
	notePlanning     = "planning"
	noteFileOutput   = "file_output"
	noteToolHint     = "tool_hint"
	noteToolGuide    = "tool_guide"
	noteAddedTools   = "added_tools"
	noteOfferedTools = "offered_tools"
	noteFallback     = "builtin_fallback"
	noteConvergence  = "convergence"
	noteLoopGuard    = "loop_guard"
	noteFinal        = "finalization"
	noteToolTurns    = "tool_turns"
	noteFacts        = "confirmed_facts"
	noteFailure      = "failure_recall"
	noteDirective    = "directive"
	noteThinking     = "thinking"
	noteDate         = "date"
	noteRunLimit     = "run_limit"
	noteRestored     = "restored_files"
	noteForked       = "forked"
	noteScope        = "scope"
	// minNoteLeftovers 是一定允許保留的過期註記字數（小視窗除外）。
	minNoteLeftovers = 12_000
	// noteLeftoverShare 代表過期註記未達輸入量的 1/4 時不值得移除：快取讀取約為重算價格的一成，
	// 移除 1/4 的內容要再送出約 45 次請求才抵得過重算，通常在那之前就會壓縮。
	noteLeftoverShare = 4
)

const harnessNoteHeader = "以下是 Harness 附加的執行狀態與流程指示，不是使用者的新訊息。請繼續目前的任務，不必回覆這則註記；同一標題的內容以最新一則為準。"

// 固定指示與第一則註記已說明規則，之後的註記只需標明來源。
const harnessNoteShortHeader = "（Harness 狀態更新，不是使用者的新訊息）"

type harnessNote struct {
	kind, text string
	// anchor 是註記前一則訊息的識別；空字串代表排在歷史最前面。
	anchor  string
	pending bool
	// event 代表只對 turn 那一輪有意義的事件，之後不再是「目前狀態」。
	event bool
	turn  int
	// thinking 是從這則註記起改用的思考程度。
	thinking string
	// tools 是從這則註記起提供的工具，見 added_tools.go。
	tools []*domain.ToolDefinition
	// run 是最近一次確認這個狀態的 Run；withdrawn 代表內容是「狀態已消失」的說明。
	run       int
	withdrawn bool
}

type runNotes struct {
	entries []harnessNote
	// sent 是上一次請求實際送出的註記；entries 之後可能已移除過期內容或加入新的註記。
	sent []harnessNote
	turn int
	run  int
	// thinking 是整段對話共用的思考程度，之後的改變由註記標示；nil 代表還沒有送出過請求。
	thinking *string
	// listed 是這一輪開頭目錄的工具名稱，註記不重複提供；nil 代表這一輪不以註記提供工具。
	listed map[string]bool
	// verified 記下內容相同、只有來源版本不同的契約，不必每一輪重新比對。
	verified map[string]string
	// leftovers 是允許保留的過期註記字數。移除過期註記會讓後面的內容重新計算，
	// 保留太多則佔用 Context，見 noteLeftovers；壓縮時也會一併移除。
	leftovers int
}

func (n *runNotes) latest(kind string) int {
	for index := len(n.entries) - 1; index >= 0; index-- {
		if n.entries[index].kind == kind {
			return index
		}
	}
	return -1
}

// setState 記錄某一類的目前狀態；內容沒變就不追加。withdrawn 是狀態消失時的說明。
func (n *runNotes) setState(kind, text, withdrawn string) {
	text = strings.TrimSpace(text)
	index := n.latest(kind)
	gone := text == ""
	if gone {
		if index < 0 || withdrawn == "" || n.entries[index].withdrawn {
			return
		}
		text = withdrawn
	}
	if index >= 0 && n.entries[index].text == text {
		n.entries[index].run = n.run
		return
	}
	n.entries = append(n.entries, harnessNote{kind: kind, text: text, pending: true, run: n.run, withdrawn: gone})
}

// nextRun 回傳下一個 Run 沿用的註記。還沒送出的註記不在上一次請求裡，不必保留。
func (n *runNotes) nextRun() *runNotes {
	next := &runNotes{turn: n.turn + 1, run: n.run + 1, thinking: n.thinking, sent: n.sent, verified: n.verified}
	for _, entry := range n.entries {
		if !entry.pending {
			next.entries = append(next.entries, entry)
		}
	}
	return next
}

// setThinking 記錄目前的思考程度。請求層級的設定屬於提示開頭，中途改變會讓整段歷史無法命中快取；
// 上游支援時改以註記標示切換的位置。回到模型預設無法用註記表示，從關閉改為開啟則需要補上固定指示，
// 這兩種情況仍重設整段對話的設定。
func (n *runNotes) setThinking(mode string, marked bool) {
	index := n.latest(noteThinking)
	if n.thinking == nil || !marked || mode == "" || *n.thinking == domain.ThinkingModeNone && mode != domain.ThinkingModeNone {
		n.thinking = &mode
		n.entries = slices.DeleteFunc(n.entries, func(entry harnessNote) bool { return entry.kind == noteThinking })
		return
	}
	if index >= 0 && n.entries[index].thinking == mode {
		n.entries[index].run = n.run
		return
	}
	if index < 0 && *n.thinking == mode {
		return
	}
	n.entries = append(n.entries, harnessNote{kind: noteThinking, text: "使用者已將思考程度調整為「" + mode + "」。", thinking: mode, pending: true, run: n.run})
}

// keepScope 決定提示開頭的目錄範圍。它排在歷史之前，改用新的內容會讓整段歷史重新計算；目錄改變時
// （建立對話分支，或修改專案的目錄）因此沿用原本的開頭，以註記說明新的範圍。實際的限制由工具執行端檢查，
// 與提示無關。沒有先前的內容，或整段歷史本來就要重新計算時，直接使用新的內容。
func (n *runNotes) keepScope(opened, current string, lost bool) string {
	switch {
	case opened == current:
		n.setState(noteScope, "", "可用的目錄已恢復為開頭所列的內容。")
		return current
	case opened == "" || current == "" || lost:
		n.entries = slices.DeleteFunc(slices.Clone(n.entries), func(entry harnessNote) bool { return entry.kind == noteScope })
		return current
	}
	n.setState(noteScope, "## 可用的目錄已改變\n開頭所列的目錄不再適用，以這裡為準。\n"+current, "")
	return opened
}

// sentWith 回傳上一次請求中依附於這段歷史的註記，重組出來的內容才會與當時相同。
func (n *runNotes) sentWith(history []domain.Message) *runNotes {
	positions, _ := notePositions(history, n.sent)
	copied := *n
	copied.entries = nil
	for _, entry := range n.sent {
		if _, found := positions[entry.anchor]; found || entry.anchor == "" {
			copied.entries = append(copied.entries, entry)
		}
	}
	return &copied
}

// noteLeftovers 決定這一輪允許保留的過期註記字數。inputTokens 是上一次請求的輸入量，約等於移除後要重新計算的量；
// 一個 token 至少對應一個字，因此直接相比偏向早一點移除。historyLimit 是歷史字元上限。
// 小視窗的空間比重算重要；prefixLost 代表整段歷史本來就要重算，此時移除沒有額外成本。
func noteLeftovers(inputTokens, historyLimit int, smallWindow, prefixLost bool) int {
	if smallWindow || prefixLost {
		return 0
	}
	return min(max(minNoteLeftovers, inputTokens/noteLeftoverShare), historyLimit/10)
}

// retirePrevious 標示先前 Run 留下、這個 Run 沒有再確認的狀態。例如先前停止副作用操作的
// 限制，不可以繼續約束新的工作。使用者還原過檔案是已經發生的事，之後仍然成立。
func (n *runNotes) retirePrevious() {
	for index, count := 0, len(n.entries); index < count; index++ {
		entry := n.entries[index]
		if entry.event || entry.withdrawn || entry.run == n.run || entry.kind == noteRestored || len(entry.tools) > 0 || n.expired(index) {
			continue
		}
		title, _, _ := strings.Cut(entry.text, "\n")
		n.setState(entry.kind, "", "較早註記中的「"+truncateMiddle(strings.TrimSpace(strings.TrimLeft(title, "# ")), 60)+"」屬於先前的工作，不再是目前狀態。")
	}
}

// addEvent 追加只針對下一次請求的指示。同樣的文字在不同回合代表不同事件，必須重送。
func (n *runNotes) addEvent(kind, text string) {
	if text = strings.TrimSpace(text); text != "" {
		n.entries = append(n.entries, harnessNote{kind: kind, text: text, pending: true, event: true, turn: n.turn + 1})
	}
}

// retryTurn 讓下一次請求沿用這一輪的事件。模型請求失敗時對話沒有新訊息，
// 指示仍然有效，也不需要再追加一份。
func (n *runNotes) retryTurn() { n.turn-- }

// snapshot 回傳目前的內容，供請求被拒收時還原。
func (n *runNotes) snapshot() runNotes {
	value := *n
	value.entries = slices.Clone(n.entries)
	return value
}

// expired 判斷註記是否已被同類的新內容取代，或是已經過去的單輪事件。
func (n *runNotes) expired(index int) bool {
	entry := n.entries[index]
	if len(entry.tools) > 0 {
		return false
	}
	if entry.event {
		return entry.turn != n.turn
	}
	return n.latest(entry.kind) != index
}

func (n *runNotes) dropExpired() {
	kept := make([]harnessNote, 0, len(n.entries))
	for index, entry := range n.entries {
		if !n.expired(index) {
			kept = append(kept, entry)
		}
	}
	n.entries = kept
}

// prepare 開始新的一輪：在計算 Context 預算之前整理過期註記，並回傳仍會送出的全部文字。
func (n *runNotes) prepare() string {
	n.turn++
	leftovers := 0
	for index, entry := range n.entries {
		if n.expired(index) {
			leftovers += utf8.RuneCountInString(entry.text)
		}
	}
	if leftovers > n.leftovers {
		n.dropExpired()
	}
	if len(n.entries) == 0 {
		return ""
	}
	texts := make([]string, 0, len(n.entries)+1)
	texts = append(texts, harnessNoteHeader)
	for _, entry := range n.entries {
		texts = append(texts, entry.text)
	}
	return joinPromptSections(texts...)
}

// weave 把註記插進這一輪要送出的歷史。history 不含仍由 UserPrompt 傳送的使用者訊息，
// 因此第一輪的註記會排在使用者訊息之前，之後各輪的位置都不變。
//
// 一律回傳新的 slice：history 可能放在下一步會覆寫的緩衝，而模型轉接層可以保留收到的請求。
func (n *runNotes) weave(history []domain.Message) []domain.Message {
	defer func() { n.sent = slices.Clone(n.entries) }()
	if len(n.entries) == 0 {
		return slices.Clone(history)
	}
	positions, tail := notePositions(history, n.entries)
	for index := range n.entries {
		if n.entries[index].pending {
			n.entries[index].anchor, n.entries[index].pending = tail, false
		}
	}
	lost := false
	for _, entry := range n.entries {
		if _, found := positions[entry.anchor]; entry.anchor != "" && !found {
			lost = true
			break
		}
	}
	if lost {
		// 註記依附的訊息已被壓縮或裁掉，開頭本來就變了；趁機移除過期內容，
		// 仍有效的狀態移到最前面。
		n.rebase(positions)
	}
	byPosition, thinking, tools := map[int][]string{}, map[int]string{}, map[int][]*domain.ToolDefinition{}
	for _, entry := range n.entries {
		position := -1
		if entry.anchor != "" {
			position = positions[entry.anchor]
		}
		byPosition[position] = append(byPosition[position], entry.text)
		if entry.thinking != "" {
			thinking[position] = entry.thinking
		}
		for _, definition := range entry.tools {
			if n.listed != nil && !n.listed[definition.Name] {
				tools[position] = append(tools[position], definition)
			}
		}
	}
	result := make([]domain.Message, 0, len(history)+len(byPosition))
	header, copied := harnessNoteHeader, 0
	for _, position := range slices.Sorted(maps.Keys(byPosition)) {
		result = append(result, history[copied:position+1]...)
		copied = position + 1
		note := harnessNoteMessage(header, byPosition[position])
		header = harnessNoteShortHeader
		if mode := thinking[position]; mode != "" {
			note.Metadata[domain.MessageThinkingMode] = mode
		}
		if added := tools[position]; len(added) > 0 {
			note.Metadata[domain.MessageAddedTools] = added
		}
		result = append(result, note)
	}
	return append(result, history[copied:]...)
}

// notePositions 回傳 entries 依附的訊息所在的位置，以及最後一則訊息的識別。
//
// 註記通常只有幾則，歷史可能有上千則，因此只記下用得到的位置，也不為每則訊息組出識別字串。
func notePositions(history []domain.Message, entries []harnessNote) (map[string]int, string) {
	wanted := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.anchor != "" {
			wanted[entry.anchor] = struct{}{}
		}
	}
	positions := make(map[string]int, len(wanted)+1)
	owner, last := "", -1
	var key, tail []byte
	for index := range history {
		message := &history[index]
		if key = key[:0]; strings.EqualFold(message.Role, "tool") {
			// 有些上游每一輪都從同樣的呼叫 ID 重新開始；加上所屬的 assistant 訊息才不會
			// 認錯位置，把註記插進後面另一批工具結果之間。
			key = append(append(key, owner...), '/')
			if message.ToolCallID != "" {
				key = append(key, "tool:"...)
				key = append(key, message.ToolCallID...)
			} else {
				key = append(key, message.ID...)
			}
		} else {
			owner = message.ID
			key = append(key, message.ID...)
		}
		if len(key) == 0 {
			continue
		}
		if _, found := wanted[string(key)]; found {
			positions[string(key)] = index
		}
		last, key, tail = index, tail, key
	}
	if last >= 0 {
		positions[string(tail)] = last
	}
	return positions, string(tail)
}

func (n *runNotes) rebase(positions map[string]int) {
	n.dropExpired()
	for index, entry := range n.entries {
		if _, found := positions[entry.anchor]; !found {
			n.entries[index].anchor = ""
		}
	}
}

func harnessNoteMessage(header string, texts []string) domain.Message {
	return domain.Message{
		Role:     "user",
		Content:  "<harness_note>\n" + header + "\n\n" + joinPromptSections(texts...) + "\n</harness_note>",
		Metadata: map[string]any{"internal": true, "phase": domain.MessagePhaseHarnessNote},
	}
}

// noteAnchor 使用重讀 transcript 後仍相同的識別。補上的中斷結果每次都有新的訊息 ID，
// 因此工具結果改用呼叫 ID。
func noteAnchor(message domain.Message) string {
	if strings.EqualFold(message.Role, "tool") && message.ToolCallID != "" {
		return "tool:" + message.ToolCallID
	}
	return message.ID
}
