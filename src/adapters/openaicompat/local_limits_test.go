package openaicompat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// localServer 依路徑回傳固定內容；沒有設定的路徑回傳 404，並記錄收到的請求。
type localServer struct {
	mu        sync.Mutex
	responses map[string]string
	requests  []string
}

func (s *localServer) set(path, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.responses[path] = body
}

func (s *localServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
	body, ok := s.responses[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func newLocalModel(t *testing.T, defaultModel string, responses map[string]string) (*Model, *localServer) {
	t.Helper()
	handler := &localServer{responses: responses}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	model, err := New(Config{BaseURL: server.URL + "/v1", APIKey: "synthetic", Model: defaultModel})
	if err != nil {
		t.Fatal(err)
	}
	return model, handler
}

func listModels(t *testing.T, model *Model) {
	t.Helper()
	if _, err := model.ListModels(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Ollama 在第一次請求才載入模型；載入前要能再查，卸載後要沿用已確認的視窗。
func TestOllamaReportsTheLoadedContextWindow(t *testing.T) {
	const loaded = `{"models":[{"name":"qwen3:latest","model":"qwen3:latest","context_length":32768}]}`
	model, server := newLocalModel(t, "qwen3", map[string]string{
		"/v1/models": `{"object":"list","data":[{"id":"qwen3:latest","owned_by":"library"}]}`,
		"/api/ps":    `{"models":[]}`,
		"/api/show":  `{"model_info":{"qwen3.context_length":262144}}`,
	})
	listModels(t, model)
	if window := model.Capabilities("").ContextWindow; window != 0 || !model.ModelLimitsPending() {
		t.Fatalf("尚未載入時不能採用模型支援的上限：%d，待查 %v", window, model.ModelLimitsPending())
	}
	server.set("/api/ps", loaded)
	listModels(t, model)
	for _, name := range []string{"", "qwen3", "qwen3:latest"} {
		if window := model.Capabilities(name).ContextWindow; window != 32768 {
			t.Errorf("%q 的視窗 = %d", name, window)
		}
	}
	if model.ModelLimitsPending() {
		t.Error("已取得視窗，不應再查")
	}
	server.set("/api/ps", `{"models":[]}`)
	listModels(t, model)
	if window := model.Capabilities("qwen3").ContextWindow; window != 32768 {
		t.Errorf("模型卸載後應沿用已確認的視窗：%d", window)
	}
	for _, request := range server.requests {
		if !strings.HasSuffix(request, "Bearer synthetic") {
			t.Errorf("原生 API 應使用相同的認證：%q", request)
		}
	}
}

func TestOllamaUsesTheConfiguredWindowBeforeLoading(t *testing.T) {
	model, _ := newLocalModel(t, "qwen3", map[string]string{
		"/v1/models": `{"data":[{"id":"qwen3:latest"}]}`,
		"/api/ps":    `{"models":[]}`,
		"/api/show":  `{"serving_context_length":65536}`,
	})
	listModels(t, model)
	if window := model.Capabilities("").ContextWindow; window != 65536 || model.ModelLimitsPending() {
		t.Fatalf("視窗 = %d，待查 %v", window, model.ModelLimitsPending())
	}
}

func TestOllamaWithoutWindowFieldIsNotRetried(t *testing.T) {
	model, _ := newLocalModel(t, "qwen3", map[string]string{
		"/v1/models": `{"data":[{"id":"qwen3:latest"}]}`,
		"/api/ps":    `{"models":[{"name":"qwen3:latest","model":"qwen3:latest"}]}`,
	})
	listModels(t, model)
	if model.Capabilities("").ContextWindow != 0 || model.ModelLimitsPending() {
		t.Fatal("舊版不提供視窗，不應持續重查")
	}
}

func TestLMStudioReportsLoadedInstances(t *testing.T) {
	model, _ := newLocalModel(t, "google/gemma", map[string]string{
		"/v1/models": `{"data":[{"id":"google/gemma"},{"id":"google/gemma:2"},{"id":"other"}]}`,
		"/api/v1/models": `{"models":[
			{"key":"google/gemma","max_context_length":262144,"loaded_instances":[
				{"id":"google/gemma","config":{"context_length":40960}},{"id":"google/gemma:2","config":{"context_length":20480}}]},
			{"key":"other","max_context_length":131072,"loaded_instances":[]}]}`,
	})
	listModels(t, model)
	for name, want := range map[string]int{"google/gemma": 20480, "google/gemma:2": 20480, "other": 0} {
		if window := model.Capabilities(name).ContextWindow; window != want {
			t.Errorf("%s 的視窗 = %d，預期 %d", name, window, want)
		}
	}
	if !model.ModelLimitsPending() {
		t.Error("尚未載入的模型之後要再查")
	}
}

func TestLlamaServerReportsItsWindow(t *testing.T) {
	props := `{"default_generation_settings":{"n_ctx":24576}}`
	model, _ := newLocalModel(t, "local", map[string]string{
		"/v1/models": `{"data":[{"id":"local","meta":{"n_ctx_train":131072}}]}`, "/props": props,
	})
	listModels(t, model)
	if window := model.Capabilities("").ContextWindow; window != 24576 {
		t.Fatalf("視窗 = %d", window)
	}
	several, _ := newLocalModel(t, "a", map[string]string{"/v1/models": `{"data":[{"id":"a"},{"id":"b"}]}`, "/props": props})
	listModels(t, several)
	if window := several.Capabilities("").ContextWindow; window != 0 {
		t.Fatalf("多個模型時無法對應，不應採用：%d", window)
	}
}

// 目錄已有視窗，或伺服器沒有這些 API 時，不得持續多送請求。
func TestLocalLimitQueriesStayBounded(t *testing.T) {
	known, server := newLocalModel(t, "m", map[string]string{"/v1/models": `{"data":[{"id":"m","max_model_len":32768}]}`})
	listModels(t, known)
	if len(server.requests) != 1 || known.Capabilities("").ContextWindow != 32768 {
		t.Fatalf("已有視窗時不應另外查詢：%v", server.requests)
	}
	unsupported, _ := newLocalModel(t, "m", map[string]string{"/v1/models": `{"data":[{"id":"m"}]}`})
	listModels(t, unsupported)
	if unsupported.ModelLimitsPending() || unsupported.Capabilities("").ContextWindow != 0 {
		t.Fatal("伺服器不支援查詢時應視為不提供")
	}
}

func TestLocalHostDetection(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "127.0.0.1": true, "::1": true, "192.168.1.20": true, "10.0.0.5": true, "ollama": true,
		"gpu.local": true, "host.docker.internal": true, "api.openai.com": false, "8.8.8.8": false, "": false,
	} {
		if got := isLocalHost(host); got != want {
			t.Errorf("isLocalHost(%q) = %v", host, got)
		}
	}
}

// 本機伺服器重用提示開頭但不一定回報；雲端只以用量回報為準。
func TestLocalEndpointsReuseThePromptPrefix(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"http://127.0.0.1:11434/v1": true, "http://gpu.local:8080/v1": true, "https://api.openai.com/v1": false, "https://proxy.example.com/v1": false,
	} {
		model, err := New(Config{BaseURL: endpoint, APIKey: "synthetic", Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if got := model.Capabilities("m").ReusesPrefix; got != want {
			t.Errorf("%s：ReusesPrefix = %v，應為 %v", endpoint, got, want)
		}
	}
}

// 雲端目錄的 max_context_length 是實際限制；標示載入狀態的目錄只代表模型支援的上限。
func TestCatalogMaxContextLength(t *testing.T) {
	_, limits, err := decodeModelCatalog([]byte(`{"data":[{"id":"cloud","max_context_length":131072},{"id":"local","state":"loaded","max_context_length":262144}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if limits["cloud"].ContextWindow != 131072 || limits["local"].ContextWindow != 0 {
		encoded, _ := json.Marshal(limits)
		t.Fatalf("limits = %s", encoded)
	}
}

// 只有供應商的官方網址算雲端；相容服務與本機都不猜測。
func TestCloudEndpointOnlyForOfficialHosts(t *testing.T) {
	for _, tc := range []struct {
		base   string
		claude bool
		want   bool
	}{
		{"https://api.openai.com/v1", false, true},
		{"https://api.anthropic.com/v1", true, true},
		{"", true, true},
		{"http://127.0.0.1:1234/v1", false, false},
		{"https://api.openai.com.example.test/v1", false, false},
		{"https://proxy.example.test/v1", true, false},
	} {
		model, err := New(Config{BaseURL: tc.base, UseClaude: tc.claude, Model: "m", APIKey: "x", MaxAttempts: 1})
		if err != nil {
			t.Fatal(err)
		}
		if got := model.Capabilities("m").CloudEndpoint; got != tc.want {
			t.Errorf("%q（claude=%v）= %v", tc.base, tc.claude, got)
		}
	}
}

// 原生 API 一時沒有回應時，不可忘記已確認的視窗；忘記後就只剩很小的後備預算，既有對話會被壓縮。
func TestLocalWindowSurvivesFailedQueries(t *testing.T) {
	const catalog = `{"models":[{"key":"qwen","loaded_instances":[{"id":"qwen","config":{"context_length":65536}}]}]}`
	model, server := newLocalModel(t, "qwen", map[string]string{
		"/v1/models":     `{"data":[{"id":"qwen"}]}`,
		"/api/v1/models": `{"models":[{"key":"qwen","loaded_instances":[]}]}`,
	})
	listModels(t, model)
	if !model.ModelLimitsPending() {
		t.Fatal("模型尚未載入，之後應再查")
	}
	server.set("/api/v1/models", "忙碌中")
	listModels(t, model)
	if !model.ModelLimitsPending() {
		t.Error("一次查詢失敗後就不再查詢")
	}
	server.set("/api/v1/models", catalog)
	listModels(t, model)
	server.set("/api/v1/models", "忙碌中")
	listModels(t, model)
	if window := model.Capabilities("qwen").ContextWindow; window != 65536 || model.ModelLimitsPending() {
		t.Errorf("查詢失敗後的視窗 = %d，待查 %v", window, model.ModelLimitsPending())
	}
}

// 被拒收後依提示以較大的視窗重新載入，就要採用新的視窗。
func TestLocalReloadReplacesLearnedLimit(t *testing.T) {
	loaded := func(window string) string {
		return `{"models":[{"key":"qwen","loaded_instances":[{"id":"qwen","config":{"context_length":` + window + `}}]}]}`
	}
	model, server := newLocalModel(t, "qwen", map[string]string{
		"/v1/models":     `{"data":[{"id":"qwen"}]}`,
		"/api/v1/models": `{"models":[{"key":"qwen","loaded_instances":[]}]}`,
	})
	check := func(step string, window int, learned bool) {
		t.Helper()
		if got := model.Capabilities("qwen"); got.ContextWindow != window || got.LearnedWindow != learned {
			t.Errorf("%s：視窗 %d（來自拒收 %v），預期 %d（%v）", step, got.ContextWindow, got.LearnedWindow, window, learned)
		}
	}
	listModels(t, model)
	model.observeContextLimit("qwen", 4096)
	check("拒收後", 4096, true)
	server.set("/api/v1/models", loaded("32768"))
	listModels(t, model)
	check("重新載入後", 32768, false)
	// 回報值沒有改變卻仍被拒收，代表實際能用的比較小。
	model.observeContextLimit("qwen", 16384)
	listModels(t, model)
	check("再次拒收後", 16384, true)
}
