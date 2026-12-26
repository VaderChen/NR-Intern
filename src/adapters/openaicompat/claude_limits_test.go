package openaicompat

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClaudeCatalogProvidesContextWindow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after_id") == "" {
			io.WriteString(w, `{"data":[{"id":"large","max_input_tokens":1000000,"max_tokens":128000}],"last_id":"large","has_more":true}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"small","max_input_tokens":200000,"max_tokens":8192},{"id":"unknown","max_input_tokens":null,"max_tokens":null}],"has_more":false}`)
	}))
	defer server.Close()
	for _, test := range []struct {
		configured            int
		large, small, unknown int
	}{{0, 0, 0, 0}, {4_096, 4_096, 4_096, 4_096}, {64_000, 64_000, 8_192, 64_000}} {
		m, err := New(Config{UseClaude: true, BaseURL: server.URL + "/v1", APIKey: "synthetic", Model: "large", MaxOutputTokens: test.configured})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.ListModels(context.Background()); err != nil {
			t.Fatal(err)
		}
		for model, want := range map[string][2]int{"large": {1_000_000, test.large}, "small": {200_000, test.small}, "unknown": {0, test.unknown}} {
			got := m.Capabilities(model)
			// 輸出上限沿用設定，只在超過模型允許的最大值時降低。
			if got.ContextWindow != want[0] || got.MaxOutputTokens != want[1] {
				t.Errorf("設定 %d、模型 %s：視窗 %d 輸出 %d，應為 %v", test.configured, model, got.ContextWindow, got.MaxOutputTokens, want)
			}
		}
	}
}
