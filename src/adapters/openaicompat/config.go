// Package openaicompat 實作 OpenAI Chat Completions 與 Responses 相容介面。
// Responses 可使用自訂 API Key 端點，或 ChatGPT/Codex OAuth 固定端點。
package openaicompat

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"AgenticService/src/providerauth"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	CodexResponsesEndpoint = "https://chatgpt.com/backend-api/codex/responses"
	CodexUsageEndpoint     = "https://chatgpt.com/backend-api/wham/usage"
)

type Config struct {
	UseClaude          bool                `json:"use_claude,omitempty"`
	UseResponses       bool                `json:"use_responses,omitempty"`
	BaseURL            string              `json:"base_url"`
	APIKey             string              `json:"api_key,omitempty"`
	AuthMode           string              `json:"auth_mode,omitempty"`
	OAuth              providerauth.Config `json:"oauth,omitempty"`
	Model              string              `json:"model"`
	InstructionRole    string              `json:"instruction_role,omitempty"`
	ExtraHeaders       map[string]string   `json:"extra_headers,omitempty"`
	DisableStreaming   bool                `json:"disable_streaming,omitempty"`
	StreamIncludeUsage bool                `json:"stream_include_usage"`
	OmitToolChoice     bool                `json:"omit_tool_choice,omitempty"`
	// DeferToolLoading 只適用於 Claude Messages：目錄外的工具以 defer_loading 宣告，
	// find_tools 的結果改用 tool_reference 載入。相容服務不一定支援，因此預設關閉。
	DeferToolLoading bool `json:"defer_tool_loading,omitempty"`
	// FastMode 只適用於 Claude 與 OpenAI 官方端點：以較高的單價換取較快的輸出，見 fast_mode.go。
	FastMode bool `json:"fast_mode,omitempty"`
	// MessageThreads 只適用於 Claude 官方端點：上游暫時保留對話，之後只送出新增的訊息，見 claude_thread.go。
	MessageThreads bool `json:"message_threads,omitempty"`
	// WebSearch 只適用於 Claude 官方端點：由 Anthropic 執行並另外計費，見 claude_search.go。
	WebSearch                    bool                                  `json:"web_search,omitempty"`
	MaxAttempts                  int                                   `json:"max_attempts,omitempty"`
	TimeoutSeconds               int                                   `json:"timeout_seconds,omitempty"`
	ConnectTimeoutSeconds        int                                   `json:"connect_timeout_seconds,omitempty"`
	ResponseHeaderTimeoutSeconds int                                   `json:"response_header_timeout_seconds,omitempty"`
	Timeout                      time.Duration                         `json:"-"`
	Logger                       *slog.Logger                          `json:"-"`
	TokenSource                  func(context.Context) (string, error) `json:"-"`
	// ContinuationKey 是安裝專屬的隨機金鑰，用來產生可跨重啟沿用的續接狀態範圍。
	ContinuationKey []byte `json:"-"`

	// ContextWindow 與 MaxOutputTokens 是這個 Provider 預設模型的限制。
	// 相容端點無法可靠探測，而用模型名稱字串比對又太脆弱，所以由設定宣告；
	// 留空代表未知，context 預算會退回 context.max_estimated_tokens。
	ContextWindow   int `json:"context_window,omitempty"`
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
	// MaxHistoryCharacters 覆寫全域的歷史字元上限（0 代表沿用全域值）。
	// 全域預設是為本機模型的 prefill 時間訂的，大視窗的雲端 Provider 可以放寬。
	MaxHistoryCharacters int `json:"max_history_characters,omitempty"`
	// ModelLimits 覆寫個別模型的限制。Workspace、Session 與 Run 都能改用同一 Provider 的其他模型，
	// 只有 Provider 層級的宣告會在這種情況下失準。
	ModelLimits map[string]ModelLimits `json:"model_limits,omitempty"`
}

type ModelLimits struct {
	ContextWindow   int `json:"context_window,omitempty"`
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
}

type Diagnostics struct {
	Protocol           string `json:"protocol"`
	Endpoint           string `json:"endpoint"`
	DefaultModel       string `json:"default_model"`
	InstructionRole    string `json:"instruction_role"`
	Streaming          bool   `json:"streaming"`
	StreamIncludeUsage bool   `json:"stream_include_usage"`
	MaxAttempts        int    `json:"max_attempts"`
	HasAPIKey          bool   `json:"has_api_key"`
	AuthMode           string `json:"auth_mode"`
	ContextWindow      int    `json:"context_window,omitempty"`
	MaxOutputTokens    int    `json:"max_output_tokens,omitempty"`
}

type Model struct {
	textToolThinking          map[string][]string // 依模型記錄上游拒絕搭配原生工具的思考程度；由 limitsMu 保護。
	completionTokenModels     sync.Map            // 此端點已確認接受 max_completion_tokens 的模型。
	toolReasoningNoneModels   sync.Map            // 此端點中，搭配函式工具時已確認使用 none 的模型。
	rejectedNoReasoningModels sync.Map            // 此端點已明確拒絕 none 的模型。
	useClaude                 bool
	continuationScope         string
	rejectedContinuations     sync.Map // 上游已拒收的續接狀態摘要。
	hasRejectedContinuations  atomic.Bool
	rejectedCachePoints       sync.Map // 此端點已拒收快取點的模型。
	textOnlyModels            sync.Map // 此端點已拒收圖片的模型與時間。
	noPDFModels               sync.Map // 模型 → 最近一次拒收 PDF 的時間。
	rejectedImages            sync.Map // 此端點已拒收的個別圖片與 PDF。
	chatItems                 itemCache[chatMessage]
	codexItems                itemCache[codexInputItem]
	claudeItems               itemCache[claudeMessage]
	officialOpenAI            bool
	officialClaude            bool
	reusesPrefix              bool
	rejectedThinkingChanges   sync.Map // 此端點已拒收中途切換思考程度的模型。
	rejectedAddedTools        sync.Map // 此端點已拒收中途新增工具的模型。
	useResponses              bool
	endpoint                  string
	apiKey                    string
	authMode                  string
	tokenSource               func(context.Context) (string, error)
	defaultModel              string
	instructionRole           string
	extraHeaders              map[string]string
	disableStreaming          bool
	streamIncludeUsage        bool
	omitToolChoice            bool
	deferToolLoading          bool
	rejectedDeferredTools     sync.Map // 此端點已拒收延後載入的模型。
	fast                      fastMode
	threads                   claudeThreads
	webSearch                 bool
	searchRejected            atomic.Bool // 上游不接受網路搜尋，例如組織停用了這項功能。
	maxAttempts               int
	contextWindow             int
	maxOutputTokens           int
	maxHistoryCharacters      int
	modelLimits               map[string]ModelLimits
	limitsMu                  sync.RWMutex
	reportedModelLimits       map[string]ModelLimits
	observedContextLimits     map[string]int
	localLimitsPending        atomic.Bool // 本機伺服器有模型尚未載入，視窗要再查一次。
	logger                    *slog.Logger
	client                    *http.Client
	lastExchange              atomic.Int64 // 上次通訊結束的實際時間（Unix 秒）。
	usageMu                   sync.RWMutex
	usageRefreshMu            sync.Mutex
	providerUsage             domain.ProviderUsage
}

func New(config Config) (*Model, error) {
	if config.UseClaude && (config.UseResponses || strings.EqualFold(strings.TrimSpace(config.AuthMode), "oauth")) {
		return nil, fmt.Errorf("Claude Messages cannot use Responses or OAuth")
	}
	authMode := strings.ToLower(strings.TrimSpace(config.AuthMode))
	if authMode == "" {
		authMode = "api_key"
	}
	if authMode != "api_key" && authMode != "oauth" {
		return nil, fmt.Errorf("auth_mode must be api_key or oauth")
	}
	if authMode == "oauth" && config.TokenSource == nil {
		return nil, fmt.Errorf("ChatGPT/Codex OAuth token source is required")
	}
	endpoint := CodexResponsesEndpoint
	if authMode != "oauth" {
		var err error
		if config.UseClaude {
			endpoint, err = claudeEndpoint(config.BaseURL)
		} else if config.UseResponses {
			endpoint, err = responsesEndpoint(config.BaseURL)
		} else {
			endpoint, err = completionEndpoint(config.BaseURL)
		}
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(config.Model) == "" {
		return nil, fmt.Errorf("provider model is required")
	}
	role := strings.ToLower(strings.TrimSpace(config.InstructionRole))
	if role == "" {
		role = "system"
	}
	if role != "system" && role != "developer" {
		return nil, fmt.Errorf("instruction_role must be system or developer")
	}
	maxAttempts := config.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	if maxAttempts > 3 {
		return nil, fmt.Errorf("max_attempts cannot exceed 3")
	}
	timeout := config.Timeout
	if timeout <= 0 {
		timeout = time.Duration(config.TimeoutSeconds) * time.Second
	}
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	connectTimeout := time.Duration(config.ConnectTimeoutSeconds) * time.Second
	if connectTimeout <= 0 {
		connectTimeout = 20 * time.Second
	}
	responseHeaderTimeout := time.Duration(config.ResponseHeaderTimeoutSeconds) * time.Second
	if responseHeaderTimeout <= 0 {
		responseHeaderTimeout = 2 * time.Minute
	}
	headers := cloneStringMap(config.ExtraHeaders)
	for name, value := range headers {
		if textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name)) == "" || strings.ContainsAny(value, "\r\n") {
			return nil, fmt.Errorf("invalid extra HTTP header %q", name)
		}
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       idleConnectionLimit,
		TLSHandshakeTimeout:   connectTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
	useClaude := config.UseClaude
	return &Model{
		useClaude:            config.UseClaude,
		continuationScope:    continuationScopeFor(config, authMode, endpoint),
		officialOpenAI:       isOfficialOpenAI(endpoint),
		officialClaude:       isOfficialClaude(endpoint),
		reusesPrefix:         isLocalEndpoint(endpoint),
		useResponses:         config.UseResponses || authMode == "oauth",
		endpoint:             endpoint,
		apiKey:               strings.TrimSpace(config.APIKey),
		authMode:             authMode,
		tokenSource:          config.TokenSource,
		defaultModel:         strings.TrimSpace(config.Model),
		instructionRole:      role,
		extraHeaders:         headers,
		disableStreaming:     config.DisableStreaming && authMode != "oauth" && !config.UseResponses,
		streamIncludeUsage:   config.StreamIncludeUsage,
		omitToolChoice:       config.OmitToolChoice,
		deferToolLoading:     config.UseClaude && config.DeferToolLoading,
		fast:                 fastMode{enabled: config.FastMode && officialAPI(endpoint, config.UseClaude)},
		webSearch:            config.WebSearch && config.UseClaude && isOfficialClaude(endpoint),
		threads:              claudeThreads{enabled: config.MessageThreads && config.UseClaude && isOfficialClaude(endpoint)},
		maxAttempts:          maxAttempts,
		contextWindow:        config.ContextWindow,
		maxOutputTokens:      config.MaxOutputTokens,
		maxHistoryCharacters: config.MaxHistoryCharacters,
		modelLimits:          cloneModelLimits(config.ModelLimits),
		logger:               logging.Or(config.Logger),
		client: &http.Client{Timeout: timeout, Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// x-api-key 不屬於 net/http 自動保護的敏感標頭，不跟隨 Claude 重導向。
			if useClaude {
				return http.ErrUseLastResponse
			}
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			return nil
		}},
	}, nil
}

func (m *Model) Diagnostics() Diagnostics {
	if m == nil {
		return Diagnostics{}
	}
	protocol := "chat"
	if m.useResponses {
		protocol = "responses"
	}
	if m.useClaude {
		protocol = "claude-messages"
	}
	return Diagnostics{
		Protocol:           protocol,
		Endpoint:           m.endpoint,
		DefaultModel:       m.defaultModel,
		InstructionRole:    m.instructionRole,
		Streaming:          !m.disableStreaming,
		StreamIncludeUsage: m.streamIncludeUsage,
		MaxAttempts:        m.maxAttempts,
		HasAPIKey:          m.apiKey != "",
		AuthMode:           m.authMode,
		ContextWindow:      m.contextWindow,
		MaxOutputTokens:    m.maxOutputTokens,
	}
}

func (m *Model) applyAuthorization(ctx context.Context, request *http.Request) error {
	if m != nil && request != nil && m.useClaude {
		request.Header.Del("Authorization")
		request.Header.Set("x-api-key", m.apiKey)
		request.Header.Set("anthropic-version", "2023-06-01")
		return nil
	}
	if m == nil || request == nil {
		return fmt.Errorf("OpenAI-compatible authorization is unavailable")
	}
	token := strings.TrimSpace(m.apiKey)
	if m.authMode == "oauth" {
		if m.tokenSource == nil {
			return fmt.Errorf("ChatGPT/Codex OAuth token source is unavailable")
		}
		value, err := m.tokenSource(ctx)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(value)
		if token == "" {
			return fmt.Errorf("ChatGPT/Codex OAuth returned an empty access token")
		}
		accountID := codexAccountID(token)
		if accountID == "" {
			return fmt.Errorf("ChatGPT/Codex OAuth token is missing chatgpt_account_id")
		}
		request.Header.Set("chatgpt-account-id", accountID)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return nil
}

// Capabilities 回報指定模型的宣告限制；未指定模型時使用 Provider 預設模型。
func (m *Model) Capabilities(model string) domain.ModelCapabilities {
	if m == nil {
		return domain.ModelCapabilities{}
	}
	model = strings.TrimSpace(model)
	if model == "" {
		model = m.defaultModel
	}
	capabilities := domain.ModelCapabilities{
		TextPlanningTools:    !m.useClaude && !m.useResponses,
		DeferredTools:        m.defersToolLoading(model),
		ThinkingChanges:      m.changesThinking(model),
		AddedTools:           m.addsTools(model),
		ContextWindow:        m.contextWindow,
		MaxOutputTokens:      m.maxOutputTokens,
		MaxHistoryCharacters: m.maxHistoryCharacters,
		CloudEndpoint:        m.officialOpenAI || m.officialClaude,
		ReusesPrefix:         m.reusesPrefix,
		RejectsImages:        m.rejectsImages(model),
		RejectsPDFs:          m.rejectsPDFs(model),
		SupportsTools:        true,
		Streaming:            m.authMode == "oauth" || !m.disableStreaming,
	}
	if limits, exists := m.modelLimits[model]; exists {
		if limits.ContextWindow > 0 {
			capabilities.ContextWindow = limits.ContextWindow
		}
		if limits.MaxOutputTokens > 0 {
			capabilities.MaxOutputTokens = limits.MaxOutputTokens
		}
	}
	// Provider 模型目錄回傳的限制是實際後端參考值，優先於人工設定。
	// 人工設定只在目錄沒有提供對應欄位時作為後備。
	m.limitsMu.RLock()
	reported, reportedExists := m.reportedModelLimits[model]
	observed := m.observedContextLimits[model]
	capabilities.TextToolThinking = m.textToolThinking[model]
	m.limitsMu.RUnlock()
	if reportedExists {
		if reported.ContextWindow > 0 {
			capabilities.ContextWindow = reported.ContextWindow
		}
		if m.useClaude {
			// Claude 目錄的 max_tokens 是參數允許的最大值，不是建議值；只用來避免超過上限被拒收。
			if reported.MaxOutputTokens > 0 {
				capabilities.MaxOutputTokens = min(capabilities.MaxOutputTokens, reported.MaxOutputTokens)
			}
		} else if reported.MaxOutputTokens > 0 {
			capabilities.MaxOutputTokens = reported.MaxOutputTokens
		}
	}
	if observed > 0 && (capabilities.ContextWindow <= 0 || observed < capabilities.ContextWindow) {
		capabilities.ContextWindow = observed
		_, capabilities.LearnedWindow = m.localServer()
	}
	return capabilities
}

func (m *Model) replaceReportedModelLimits(values map[string]ModelLimits) {
	if m == nil {
		return
	}
	m.limitsMu.Lock()
	updated := cloneModelLimits(values)
	for model, limits := range updated {
		previous := m.reportedModelLimits[model].ContextWindow
		if previous > 0 && limits.ContextWindow > previous {
			// 同一模型的目錄容量已擴大，舊部署的拒收上限不再適用。
			delete(m.observedContextLimits, model)
		}
	}
	m.reportedModelLimits = updated
	m.limitsMu.Unlock()
}

func cloneModelLimits(input map[string]ModelLimits) map[string]ModelLimits {
	if len(input) == 0 {
		return nil
	}
	result := make(map[string]ModelLimits, len(input))
	for key, value := range input {
		result[strings.TrimSpace(key)] = value
	}
	return result
}

func completionEndpoint(baseURL string) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid OpenAI-compatible base URL %q", baseURL)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("OpenAI-compatible base URL must use http or https")
	}
	if !strings.HasSuffix(strings.TrimRight(parsed.Path, "/"), "/chat/completions") {
		parsed.Path = strings.TrimRight(parsed.Path, "/") + "/chat/completions"
	} else {
		parsed.Path = strings.TrimRight(parsed.Path, "/")
	}
	return parsed.String(), nil
}

func cloneStringMap(input map[string]string) map[string]string {
	result := make(map[string]string, len(input))
	for key, value := range input {
		result[strings.TrimSpace(key)] = value
	}
	return result
}

// 實際拒收容量只存於目前 Provider 實例，重建設定後重新探測。
func (m *Model) observeContextLimit(model string, limit int) {
	if limit <= 0 {
		return
	}
	m.limitsMu.Lock()
	defer m.limitsMu.Unlock()
	if m.observedContextLimits == nil {
		m.observedContextLimits = make(map[string]int)
	}
	if old := m.observedContextLimits[model]; old == 0 || limit < old {
		m.observedContextLimits[model] = limit
	}
}
