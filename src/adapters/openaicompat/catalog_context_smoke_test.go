package openaicompat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCatalogRefreshUsesLoadedContext(t *testing.T) {
	var window atomic.Int64
	window.Store(16384)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"models":["local"],"data":[
			{"id":"local","context_length":2097152,"meta":{"n_ctx":%d,"n_ctx_train":2097152}},
			{"id":"training-only","meta":{"n_ctx_train":1048576}},
			{"id":"flat","context_window":32768,"meta":{"n_ctx":"unknown"}}]}`, window.Load())
	}))
	defer server.Close()
	m, err := New(Config{BaseURL: server.URL + "/v1", Model: "local"})
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		t.Helper()
		names, err := m.ListModels(context.Background())
		if err != nil || len(names) != 3 {
			t.Fatalf("模型數量 %d，錯誤 %v", len(names), err)
		}
	}
	refresh()
	if m.Capabilities("").ContextWindow != 16384 || m.Capabilities("training-only").ContextWindow != 0 || m.Capabilities("flat").ContextWindow != 32768 {
		t.Fatal("未依載入容量及模型分別取得限制")
	}
	m.observeContextLimit("local", 8192)
	refresh()
	if m.Capabilities("local").ContextWindow != 8192 {
		t.Fatal("相同目錄覆蓋了上游拒收紀錄")
	}
	window.Store(1048576)
	refresh()
	if m.Capabilities("").ContextWindow != 1048576 {
		t.Fatal("來源已擴容，仍使用舊容量")
	}
}
