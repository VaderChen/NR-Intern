package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	localLimitTimeout  = 2 * time.Second
	maxLocalLimitBytes = 1024 * 1024
)

// addLocalModelLimits 補上本機模型伺服器實際載入的視窗。
//
// Ollama、LM Studio 與 llama.cpp 的 OpenAI 相容目錄不一定包含視窗，但各自的原生 API 會回報。
// 不知道視窗就只能使用很小的後備預算，反覆壓縮對話；本機伺服器的實際視窗也可能比後備預算更小，
// 超過時有些伺服器會直接截掉開頭的指示。只採用執行中的值，模型支援的最大長度不代表目前的設定。
//
// 只查詢使用 Chat Completions 協定的本機與區網位址，而且目錄已經提供全部視窗時不查詢；
// 雲端服務不會收到額外的請求。
func (m *Model) addLocalModelLimits(ctx context.Context, models []string, limits map[string]ModelLimits) map[string]ModelLimits {
	base, local := m.localServer()
	if !local {
		return limits
	}
	unknown := func(model string) bool { return limits[model].ContextWindow <= 0 }
	missing := make([]string, 0, len(models))
	for _, model := range models {
		if unknown(model) {
			missing = append(missing, model)
		}
	}
	if len(missing) == 0 {
		m.localLimitsPending.Store(false)
		return limits
	}
	if limits == nil {
		limits = map[string]ModelLimits{}
	}
	if m.defaultModel != "" && unknown(m.defaultModel) {
		missing = append(missing, m.defaultModel)
	}
	set := func(model string, window int) {
		if model = strings.TrimSpace(model); model != "" && window > 0 && unknown(model) {
			value := limits[model]
			value.ContextWindow = window
			limits[model] = value
		}
	}
	origin := url.URL{Scheme: base.Scheme, Host: base.Host}
	recognized := m.ollamaLimits(ctx, origin, set) || m.lmStudioLimits(ctx, origin, set)
	if !recognized && len(models) == 1 {
		// /props 只描述目前載入的一個模型，有多個模型時無法對應。
		m.llamaServerLimit(ctx, origin, models[0], set)
	}
	pending := false
	m.limitsMu.Lock()
	for _, model := range missing {
		previous, loaded := m.reportedModelLimits[model].ContextWindow, limits[model].ContextWindow
		if loaded > previous && loaded > m.observedContextLimits[model] {
			// 模型已用更大的視窗重新載入，先前拒收時得知的上限不再適用。拒收當時若已回報
			// 同樣的值（previous），代表實際能用的比回報的小，仍以拒收為準。
			delete(m.observedContextLimits, model)
		}
		// 閒置而卸載的模型，或原生 API 一時沒有回應時查不到視窗；沿用上次確認的值，
		// 避免既有對話突然被壓縮。
		set(model, previous)
		pending = pending || model != "" && unknown(model)
	}
	m.limitsMu.Unlock()
	// 模型在第一次請求時才載入，之後就查得到；無法辨識的伺服器則不必再查。
	// 先前辨識得出、這次沒有回應的伺服器仍要再查。
	m.localLimitsPending.Store(pending && (recognized || m.localLimitsPending.Load()))
	return limits
}

// localServer 回傳可以用原生 API 查詢視窗的本機伺服器位址。
func (m *Model) localServer() (*url.URL, bool) {
	base, err := url.Parse(m.endpoint)
	return base, err == nil && !m.useResponses && !m.useClaude && isLocalHost(base.Hostname())
}

// ModelLimitsPending 代表伺服器能回報視窗，但有模型尚未載入，之後應該再查一次。
func (m *Model) ModelLimitsPending() bool {
	return m != nil && m.localLimitsPending.Load()
}

// ollamaLimits 讀取執行中的模型；預設模型尚未載入時，改查明確設定的視窗。
func (m *Model) ollamaLimits(ctx context.Context, origin url.URL, set func(string, int)) bool {
	var running struct {
		Models *[]struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	origin.Path = "/api/ps"
	if !m.localJSON(ctx, http.MethodGet, origin.String(), nil, &running) || running.Models == nil {
		return false
	}
	setName := func(name string, window int) {
		set(name, window)
		// 省略標籤等同 :latest，設定中的模型名稱兩種寫法都可能出現。
		if short, found := strings.CutSuffix(name, ":latest"); found {
			set(short, window)
		} else if !strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
			set(name+":latest", window)
		}
	}
	loaded, reported := false, len(*running.Models) == 0
	for _, model := range *running.Models {
		reported = reported || model.ContextLength > 0
		setName(model.Name, model.ContextLength)
		setName(model.Model, model.ContextLength)
		loaded = loaded || strings.TrimSuffix(model.Model, ":latest") == strings.TrimSuffix(m.defaultModel, ":latest")
	}
	if !loaded && m.defaultModel != "" {
		var shown struct {
			ServingContextLength int `json:"serving_context_length"`
		}
		origin.Path = "/api/show"
		if m.localJSON(ctx, http.MethodPost, origin.String(), map[string]string{"model": m.defaultModel}, &shown) {
			setName(m.defaultModel, shown.ServingContextLength)
		}
	}
	// 舊版列得出執行中的模型但沒有視窗欄位，再查也不會有結果。
	return reported
}

// lmStudioLimits 讀取已載入實例的視窗。同一個模型有多個實例時採用最小值，請求可能交給任何一個。
func (m *Model) lmStudioLimits(ctx context.Context, origin url.URL, set func(string, int)) bool {
	var catalog struct {
		Models *[]struct {
			Key       string `json:"key"`
			Instances []struct {
				ID     string `json:"id"`
				Config struct {
					ContextLength int `json:"context_length"`
				} `json:"config"`
			} `json:"loaded_instances"`
		} `json:"models"`
	}
	origin.Path = "/api/v1/models"
	if !m.localJSON(ctx, http.MethodGet, origin.String(), nil, &catalog) || catalog.Models == nil {
		return false
	}
	for _, model := range *catalog.Models {
		smallest := 0
		for _, instance := range model.Instances {
			window := instance.Config.ContextLength
			if instance.ID != model.Key {
				set(instance.ID, window)
			}
			if window > 0 && (smallest == 0 || window < smallest) {
				smallest = window
			}
		}
		set(model.Key, smallest)
	}
	return true
}

func (m *Model) llamaServerLimit(ctx context.Context, origin url.URL, model string, set func(string, int)) {
	var props struct {
		Settings struct {
			ContextWindow int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	origin.Path = "/props"
	if m.localJSON(ctx, http.MethodGet, origin.String(), nil, &props) {
		set(model, props.Settings.ContextWindow)
	}
}

// localJSON 讀取選用的原生 API；不支援、逾時或格式不符都視為沒有資料，不影響模型目錄。
func (m *Model) localJSON(ctx context.Context, method, endpoint string, body, target any) bool {
	ctx, cancel := context.WithTimeout(ctx, localLimitTimeout)
	defer cancel()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return false
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, payload)
	if err != nil {
		return false
	}
	for name, value := range m.extraHeaders {
		request.Header.Set(name, value)
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if m.applyAuthorization(ctx, request) != nil {
		return false
	}
	// 只信任設定中的主機，不把認證帶到重新導向的位址。
	client := *m.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64*1024))
		return false
	}
	return json.NewDecoder(io.LimitReader(response.Body, maxLocalLimitBytes)).Decode(target) == nil
}

func isLocalEndpoint(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	return err == nil && isLocalHost(parsed.Hostname())
}

// isLocalHost 判斷位址是否在本機或區網。沒有網域的主機名稱通常是區網機器或容器服務。
func isLocalHost(host string) bool {
	if address, err := netip.ParseAddr(host); err == nil {
		address = address.Unmap()
		return address.IsLoopback() || address.IsPrivate() || address.IsLinkLocalUnicast()
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host != "" && (!strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal"))
}
