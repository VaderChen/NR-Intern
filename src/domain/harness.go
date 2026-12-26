package domain

import (
	"context"
	"io"
	"strings"
	"time"
)

const (
	SessionEntryMessage           = "message"
	SessionEntryOperationStarted  = "operation_started"
	SessionEntryOperationFinished = "operation_finished"
	SessionEntryTurnStarted       = "turn_started"
	SessionEntryTurnFinished      = "turn_finished"
	SessionEntryToolStarted       = "tool_started"
	SessionEntryToolFinished      = "tool_finished"
	SessionEntryCompaction        = "compaction"
	// SessionEntryToolResultsCleared 記錄較舊的工具結果已移出提示的範圍；完整結果仍在原本的紀錄中。
	SessionEntryToolResultsCleared  = "tool_results_cleared"
	SessionEntryMemoryRecall        = "memory_recall"
	SessionEntryCompletionCheck     = "completion_check"
	SessionEntryPlanCompletionCheck = "plan_completion_check"
	// SessionEntryMessagesRetracted 標記「從某則訊息起的內容不再屬於這個對話」。
	//
	// 重新提問要把上一次的回答與過程清掉，但 transcript 是 append-only 的稽核
	// 記錄，刪檔案會讓「當時到底發生什麼」永遠查不回來。因此改成追加一筆撤回
	// 記錄：組裝對話時略過被撤回的區段，原始內容仍完整留在 transcript 裡。
	SessionEntryMessagesRetracted = "messages_retracted"
)

const (
	OperationStatusRunning   = "running"
	OperationStatusCompleted = "completed"
	OperationStatusFailed    = "failed"
	OperationStatusCanceled  = "canceled"
)

// MessagePhaseHarnessNote 標示 Harness 附在歷史中的狀態註記。它以 user 角色傳送，
// 但不是使用者發言，也不寫進 transcript。
const MessagePhaseHarnessNote = "harness_note"

// MessageThinkingMode 是註記 Metadata 的欄位：從這則註記起改用的思考程度，見 ModelRequest.BaseThinkingMode。
// 使用者訊息的 Metadata 另有 Run 自己的 thinking_mode，兩者不可混用。
const MessageThinkingMode = "harness_note_thinking"

// MessageAddedTools 是註記 Metadata 的欄位：從這則註記起才提供的工具（[]*ToolDefinition），不在 ModelRequest.Tools 內。
// 只送往回報 ModelCapabilities.AddedTools 的模型。
const MessageAddedTools = "harness_note_tools"

// AddedTools 回傳這則註記提供的工具；其他訊息沒有。
func (message *Message) AddedTools() []*ToolDefinition {
	if len(message.Metadata) == 0 || message.Metadata["phase"] != MessagePhaseHarnessNote {
		return nil
	}
	tools, _ := message.Metadata[MessageAddedTools].([]*ToolDefinition)
	return tools
}

type Usage struct {
	InputTokens  int `json:"input_tokens,omitempty"`
	OutputTokens int `json:"output_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens,omitempty"`
	// CacheReadTokens 與 CacheWriteTokens 是 Provider 回報的 prompt caching 用量，
	// 已包含在 InputTokens 內，不可再加進總量。只有 Provider 有回報時才非零，
	// 用來確認快取是否真的命中。
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	// Fast 表示上游回報以快速模式執行；快速模式的單價不同。
	Fast bool `json:"fast,omitempty"`
	// WebSearches 是上游執行並另外計費的網路搜尋次數。
	WebSearches int `json:"web_searches,omitempty"`
	// RequestTokens 是請求本身的輸入量，只在與 InputTokens 不同時才有：上游執行搜尋時會多次推論，
	// InputTokens 是合計，適合計費，但不代表上下文的長度。
	RequestTokens int `json:"request_tokens,omitempty"`
}

// ContextTokens 是這次請求佔用的上下文長度。
func (usage Usage) ContextTokens() int {
	if usage.RequestTokens > 0 {
		return usage.RequestTokens
	}
	return usage.InputTokens
}

// Add 累加 Provider 回報的單輪用量；Provider 偶爾不提供 total_tokens，
// 此時用 input 與 output 補足，讓預算與歷史統計都維持同一套計算方式。
func (usage *Usage) Add(value Usage) {
	if usage == nil {
		return
	}
	usage.InputTokens += value.InputTokens
	usage.OutputTokens += value.OutputTokens
	usage.CacheReadTokens += value.CacheReadTokens
	usage.CacheWriteTokens += value.CacheWriteTokens
	usage.Fast = usage.Fast || value.Fast
	usage.WebSearches += value.WebSearches
	if value.TotalTokens > 0 {
		usage.TotalTokens += value.TotalTokens
	} else {
		usage.TotalTokens += value.InputTokens + value.OutputTokens
	}
}

func (usage Usage) Total() int {
	if usage.TotalTokens > 0 {
		return usage.TotalTokens
	}
	return usage.InputTokens + usage.OutputTokens
}

// ModelPrice 是可由設定檔提供的模型單價，單位為每一百萬 token 的美元。
// 價格不寫死在程式中，因為同一模型可能經由不同 Provider 或自架服務計價。
type ModelPrice struct {
	InputPerMillion  float64 `json:"input_per_million"`
	OutputPerMillion float64 `json:"output_per_million"`
	// 快取讀取與寫入的單價；未設定時以一般輸入單價計算，不猜測折扣。
	CacheReadPerMillion  *float64 `json:"cache_read_per_million,omitempty"`
	CacheWritePerMillion *float64 `json:"cache_write_per_million,omitempty"`
	// FastMultiplier 是快速模式相對於上述單價的倍率；未設定時不估算快速模式的成本。
	FastMultiplier float64 `json:"fast_multiplier,omitempty"`
	// WebSearchPerThousand 是每一千次網路搜尋的費用；未設定時不估算用過搜尋的成本。
	WebSearchPerThousand *float64 `json:"web_search_per_thousand,omitempty"`
	Currency             string   `json:"currency,omitempty"`
}

// RunUsage 是單一 Run 的最終用量快照。EstimatedCostUSD 使用指標區分
// 「尚未設定價格」與確實算出的零成本；沒有價格時不應猜測金額。
type RunUsage struct {
	ProviderID   string `json:"provider_id,omitempty"`
	Model        string `json:"model,omitempty"`
	InputTokens  int    `json:"input_tokens,omitempty"`
	OutputTokens int    `json:"output_tokens,omitempty"`
	TotalTokens  int    `json:"total_tokens,omitempty"`
	// 快取用量已包含在 InputTokens 內，不可再加進總量；Provider 沒有回報時省略。
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	// WebSearches 是上游執行並另外計費的網路搜尋次數。
	WebSearches int `json:"web_searches,omitempty"`
	// Fast 表示這份明細以快速模式執行；同一個模型的兩種速度分開列出。
	Fast             bool     `json:"fast,omitempty"`
	EstimatedCostUSD *float64 `json:"estimated_cost_usd,omitempty"`
	Currency         string   `json:"currency,omitempty"`
	// ByModel 將背景摘要與主模型分開，避免套錯價格。只使用一層明細。
	ByModel []RunUsage `json:"by_model,omitempty"`
}

// SessionUsage 是依 Session 所有 Run 即時彙總的統計，不作為 Session metadata
// 落盤；ByModel 讓使用者能辨識不同 Provider／模型的用量來源。
type SessionUsage struct {
	InputTokens      int        `json:"input_tokens"`
	OutputTokens     int        `json:"output_tokens"`
	TotalTokens      int        `json:"total_tokens"`
	CacheReadTokens  int        `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int        `json:"cache_write_tokens,omitempty"`
	WebSearches      int        `json:"web_searches,omitempty"`
	EstimatedCostUSD *float64   `json:"estimated_cost_usd,omitempty"`
	Currency         string     `json:"currency,omitempty"`
	ByModel          []RunUsage `json:"by_model,omitempty"`
}

type ToolCall struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
	// 只由 Harness 綁定，不接受模型或 HTTP 呼叫端設定。
	ExpectedContractID string `json:"-"`
}

type ToolDefinition struct {
	Name        string         `json:"name"`
	Label       string         `json:"label,omitempty"`
	Version     string         `json:"version,omitempty"`
	Category    string         `json:"category,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
	// OutputSchema 與 ServerInstructions 主要由 MCP 使用。OutputSchema 讓
	// instruction tool protocol 能知道工具回傳的資料形狀；ServerInstructions
	// 保留 MCP initialize 的使用提示，由 Harness 以「外部資料」邊界提供給模型。
	OutputSchema       map[string]any `json:"output_schema,omitempty"`
	ServerInstructions string         `json:"server_instructions,omitempty"`
	Platforms          []string       `json:"platforms,omitempty"`
	Capabilities       []string       `json:"capabilities,omitempty"`
	ReadOnly           bool           `json:"read_only,omitempty"`
	RequiresPermission bool           `json:"requires_permission,omitempty"`
	ContractID         string         `json:"contract_id,omitempty"`
	// Deferred 表示這次請求只宣告這個工具，不放進提示開頭；模型要先經由搜尋結果的
	// 引用才會看到定義。只用於送往支援此能力的 Provider，不屬於工具契約。
	Deferred bool `json:"-"`
}

// ToolResultReadName 是續讀已截短工具結果的內建工具。截短註記會直接點名它，
// 因此名稱由 Harness 與工具實作共用。
const ToolResultReadName = "tool_result_read"

// ShellJobToolName 是查看背景命令的內建工具，與 shell_exec 一起提供。
const ShellJobToolName = "shell_job"

type ToolCatalogEntry struct {
	Definition        ToolDefinition `json:"definition"`
	Allowed           bool           `json:"allowed"`
	Available         bool           `json:"available"`
	UnavailableReason string         `json:"unavailable_reason,omitempty"`
}

type ToolExecution struct {
	ToolCallID string         `json:"tool_call_id"`
	ToolName   string         `json:"tool_name"`
	Content    string         `json:"content"`
	Details    map[string]any `json:"details,omitempty"`
	IsError    bool           `json:"is_error,omitempty"`
	Terminate  bool           `json:"terminate,omitempty"`
	// Images 是工具回傳的圖片原始內容，由 Harness 縮小並保存後才附給模型。
	Images [][]byte `json:"-"`
	// Document 取得沒有文字層、只能看畫面的 PDF 頁面，超過指定的位元組數時回傳錯誤；source 見 ImageRef.Source。
	// 只有允許把 PDF 送給模型時，Harness 才會呼叫。
	Document func(limit int64) (data []byte, source string, err error) `json:"-"`
	// DocumentName 是 Document 的檔名。
	DocumentName string `json:"-"`
}

type ModelRequest struct {
	SessionID    string `json:"session_id"`
	ProviderID   string `json:"provider_id,omitempty"`
	Model        string `json:"model,omitempty"`
	ThinkingMode string `json:"thinking_mode,omitempty"`
	// BaseThinkingMode 是對話開始時的思考程度；只在 History 帶有 MessageThinkingMode 時使用，
	// 該訊息之後改用它標示的程度。不支援的轉接層只看 ThinkingMode。
	BaseThinkingMode string `json:"-"`
	ToolChoice       string `json:"tool_choice,omitempty"`
	// SystemPrompt、HostPrompt、ToolPrompt、PhasePrompt、ContextPrompt、History 與 UserPrompt
	// 保持獨立，讓 Provider adapter 以不同訊息區段編碼，不把權限、工具資料、
	// Harness 階段控制與使用者內容混在一起。
	SystemPrompt  string           `json:"system_prompt"`
	HostPrompt    string           `json:"host_prompt,omitempty"`
	ToolPrompt    string           `json:"tool_prompt,omitempty"`
	PhasePrompt   string           `json:"phase_prompt,omitempty"`
	ContextPrompt string           `json:"context_prompt,omitempty"`
	History       []Message        `json:"history,omitempty"`
	UserPrompt    string           `json:"user_prompt,omitempty"`
	Tools         []ToolDefinition `json:"tools,omitempty"`
	Metadata      map[string]any   `json:"metadata,omitempty"`
	// ToolReferences 以工具呼叫 ID 對應該次搜尋結果載入的工具名稱。轉接層只對
	// Tools 內標為 Deferred 的名稱送出引用，其餘情況照常送出文字結果。
	ToolReferences map[string][]string `json:"-"`
	// HistoryRewritten 代表這次請求剛改寫過較早的歷史，只有上一個 CacheBoundary 以前與先前相同。
	HistoryRewritten bool `json:"-"`
	// OpenImage 開啟 History 中的圖片，讀到的內容一定是 Size 個 bytes，與保存時不同則回傳錯誤；
	// nil 代表這次請求不送圖片。
	OpenImage func(context.Context, ImageRef) (io.ReadCloser, error) `json:"-"`
}

type ModelResponse struct {
	Continuation      *ModelContinuation `json:"continuation,omitempty"`
	ProviderID        string             `json:"provider_id,omitempty"`
	ProviderRequestID string             `json:"provider_request_id,omitempty"`
	Model             string             `json:"model,omitempty"`
	Content           string             `json:"content,omitempty"`
	Reasoning         string             `json:"reasoning,omitempty"`
	ToolCalls         []ToolCall         `json:"tool_calls,omitempty"`
	StopReason        string             `json:"stop_reason,omitempty"`
	Refusal           *ModelRefusal      `json:"refusal,omitempty"`
	Usage             Usage              `json:"usage,omitempty"`
}

// ModelRefusal 是供應商安全機制拒絕要求時附帶的說明；兩個欄位都可能是空的。
// 模型自行以文字婉拒時沒有這項資料。
type ModelRefusal struct {
	Category    string `json:"category,omitempty"`
	Explanation string `json:"explanation,omitempty"`
}

const (
	ModelEventTextDelta     = "text_delta"
	ModelEventThinkingDelta = "thinking_delta"
	ModelEventToolCallDelta = "tool_call_delta"
	ModelEventUsage         = "usage"
	ModelEventProgress      = "progress"
)

// ModelEvent 是 Provider 串流過程的結構化事件。
//
// 這裡刻意不是單純的 {type, text}：工具參數在 adapter 內部累積完才一次吐出時，
// 前端無法顯示工具呼叫的形成過程；thinking 與 usage 同樣需要能被獨立辨識。
// Delta 對 text_delta、thinking_delta、progress 是增量文字，
// 對 tool_call_delta 則是該次工具參數的片段。
type ModelEvent struct {
	Type     string         `json:"type"`
	Delta    string         `json:"delta,omitempty"`
	ToolCall *ToolCallDelta `json:"tool_call,omitempty"`
	Usage    *Usage         `json:"usage,omitempty"`
}

// ToolCallDelta 描述目前正在累積的工具呼叫。Index 是同一則訊息內的工具呼叫序號，
// ID 與 Name 在 Provider 尚未送出前可能為空。
type ToolCallDelta struct {
	Index int    `json:"index"`
	ID    string `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
}

// ModelCapabilities 是後端設定宣告的模型限制。
//
// OpenAI-compatible 端點無法可靠地被探測，用模型名稱字串比對又太脆弱，
// 因此這些值由設定提供；ContextWindow 為 0 代表未知，此時退回設定的固定預算。
type ModelCapabilities struct {
	// TextPlanningTools 表示切至規劃專用目錄時，可用文字工具協定避開上游工具文法。
	TextPlanningTools bool `json:"-"`
	// TextToolThinking 是上游已拒絕搭配原生工具的思考程度（空字串代表沒有指定）；這些組合一開始就用文字工具協定。
	TextToolThinking []string `json:"-"`
	// DeferredTools 表示工具定義可以延後載入：之後才取得的工具接在對話後面，
	// 不會改變提示開頭，先前的快取仍然有效。
	DeferredTools bool `json:"-"`
	// ThinkingChanges 表示可在對話中途改變思考程度，而不改變提示開頭。
	ThinkingChanges bool `json:"-"`
	// AddedTools 表示可在對話中途以註記提供新的工具定義，而不改變提示開頭。
	AddedTools      bool `json:"-"`
	ContextWindow   int  `json:"context_window,omitempty"`
	MaxOutputTokens int  `json:"max_output_tokens,omitempty"`
	SupportsTools   bool `json:"supports_tools"`
	Streaming       bool `json:"streaming"`
	// MaxHistoryCharacters 覆寫全域的歷史字元上限（0 代表沿用全域值）。
	//
	// 全域預設是為本機模型的 prefill 時間訂的，對大視窗的雲端 Provider 太保守：
	// 262K 視窗的 Provider 會在約 25% 使用率就被壓縮。這個欄位讓每個 Provider
	// 各自決定，而不是用一個值同時服務兩種差異極大的情況。
	MaxHistoryCharacters int `json:"max_history_characters,omitempty"`
	// CloudEndpoint 代表網址是供應商的官方雲端服務，沒有本機模型的 prefill 時間問題。
	CloudEndpoint bool `json:"-"`
	// ReusesPrefix 代表本機推論伺服器：開頭與上一次請求相同的部分不會重算。有些伺服器不在用量中
	// 回報重用的數量，因此不能只看用量判斷。
	ReusesPrefix bool `json:"-"`
	// LearnedWindow 代表 ContextWindow 是被拒收時得知的上限，而且本機伺服器查得到實際載入的值；
	// 使用者可能已用更大的視窗重新載入，新的 Run 應再確認一次。
	LearnedWindow bool `json:"-"`
	// RejectsImages 代表上游已拒收這個模型的圖片。
	RejectsImages bool `json:"-"`
	// RejectsPDFs 代表上游已拒收這個模型的 PDF。
	RejectsPDFs bool `json:"-"`
}

// UnresolvedToolFailure 是尚無相同操作／資源成功證據的工具失敗或未知結果。
type UnresolvedToolFailure struct {
	ToolCallID string `json:"tool_call_id"`
	ToolName   string `json:"tool_name"`
	Summary    string `json:"summary,omitempty"`
}

// RunCompletion 記錄這次 run 的完成度判定結果。
//
// 沒有它時，「工具全部成功後完成」與「工具失敗後照樣宣稱完成」在 API 上
// 完全無法區分，兩者都只是 status=completed。
type RunCompletion struct {
	ChecksPerformed    int                     `json:"checks_performed"`
	UnresolvedFailures []UnresolvedToolFailure `json:"unresolved_failures,omitempty"`
	FinishCheck        *RunFinishCheck         `json:"finish_check,omitempty"`
}

const (
	FinishCheckPassed      = "passed"
	FinishCheckFailed      = "failed"
	FinishCheckUnavailable = "unavailable"
)

// RunFinishCheck 是結束前的檢查程式對這次 Run 的最後判定。
type RunFinishCheck struct {
	// Status 為 passed、failed 或 unavailable（檢查程式沒有正常完成）。
	Status string `json:"status"`
	// Objections 是檢查不合格的次數。
	Objections int `json:"objections"`
}

// RunFinish 是模型準備結束時交給檢查程式的內容。
type RunFinish struct {
	RunID  string
	Answer string
	// Tools 是這次 Run 執行過的工具名稱，依名稱排序且不重複。
	Tools []string
	// Objections 是先前不合格的次數，檢查程式可以據此決定是否繼續要求。
	Objections int
}

// RetractedFromMessageID 取出撤回記錄指向的起點訊息 ID；不是撤回記錄時回傳空字串。
// 讀取 transcript 的每一端都要用同一套判讀，否則模型看到的對話會跟畫面不一致。
func RetractedFromMessageID(entry SessionEntry) string {
	if entry.Type != SessionEntryMessagesRetracted {
		return ""
	}
	value, _ := entry.Data["from_message_id"].(string)
	return strings.TrimSpace(value)
}

type SessionEntry struct {
	ID        string         `json:"id"`
	SessionID string         `json:"session_id"`
	Sequence  int64          `json:"sequence"`
	Type      string         `json:"type"`
	Message   *Message       `json:"message,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

// ContextCompactionResult 是一次手動壓縮的結果。
//
// 使用者按下「立即壓縮」之後要看得到究竟發生了什麼：壓了幾則、估算從多少降到多少。
// 沒有這些數字，按鈕按下去跟沒按一樣，只能再開一輪看百分比有沒有變。
type ContextCompactionResult struct {
	Compacted             bool   `json:"compacted"`
	Reason                string `json:"reason,omitempty"`
	CompactedMessages     int    `json:"compacted_messages"`
	RetainedMessages      int    `json:"retained_messages"`
	EstimatedTokensBefore int    `json:"estimated_tokens_before"`
	EstimatedTokensAfter  int    `json:"estimated_tokens_after"`
	BudgetTokens          int    `json:"budget_tokens"`
}
