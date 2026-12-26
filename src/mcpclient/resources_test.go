package mcpclient

import (
	"AgenticService/src/domain"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type resourceServer struct {
	*mcp.Server
	config      ServerConfig
	connections atomic.Int64
	toolLists   atomic.Int64
	promptLists atomic.Int64
}

func newResourceServer(t *testing.T, options *mcp.ServerOptions) *resourceServer {
	t.Helper()
	value := &resourceServer{Server: mcp.NewServer(&mcp.Implementation{Name: "resources", Version: "1"}, options)}
	value.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			switch method {
			case "initialize":
				value.connections.Add(1)
			case "prompts/list":
				value.promptLists.Add(1)
			case "tools/list":
				value.toolLists.Add(1)
			}
			return next(ctx, method, request)
		}
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return value.Server }, nil)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	value.config = ServerConfig{ID: "docs", Enabled: true, Transport: TransportStreamableHTTP, URL: server.URL}
	return value
}

func (s *resourceServer) addReport() {
	s.AddResource(&mcp.Resource{URI: "report://daily", Name: "daily", Title: "每日報表", MIMEType: "text/markdown", Description: "昨日產量\n與異常", Size: 42},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "report://daily", MIMEType: "text/markdown", Text: "產量 1,024 片"}}}, nil
		})
}

func (s *resourceServer) addLinkTool(uri string) {
	mcp.AddTool(s.Server, &mcp.Tool{Name: "find"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		size := int64(9)
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.ResourceLink{URI: uri, Name: "結果", MIMEType: "text/plain", Size: &size}, &mcp.ResourceLink{URI: uri + "2", Name: "結果二"},
		}}, nil, nil
	})
}

func toolNames(t *testing.T, manager *Manager) []string {
	t.Helper()
	definitions, err := manager.Definitions(t.Context(), domain.Session{})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}

func run(t *testing.T, manager *Manager, name string, arguments map[string]any) domain.ToolExecution {
	t.Helper()
	result, err := manager.Execute(t.Context(), domain.Session{ID: "session"}, domain.ToolCall{ID: domain.NewID("call"), Name: name, Arguments: arguments}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

const readerName = "mcp__docs__resources_read"

// 只提供資源的 Server 也能使用：可以列出、依連結讀取；讀錯 URI 只是一般的工具錯誤，連線不受影響。
func TestResourcesCanBeListedAndRead(t *testing.T) {
	server := newResourceServer(t, nil)
	server.addReport()
	image := []byte("\x89PNG\r\n\x1a\n")
	server.AddResource(&mcp.Resource{URI: "report://chart.png", Name: "chart.png"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "report://chart.png", MIMEType: "image/png", Blob: image}, {URI: "report://raw", MIMEType: "application/zip", Blob: []byte("PK")}}}, nil
	})
	server.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "lot://{id}", Name: "lot", Description: strings.Repeat("批次", 200)}, func(_ context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: request.Params.URI, Text: "批次 " + request.Params.URI}}}, nil
	})
	manager := newTestManager(t, server.config)
	if names := toolNames(t, manager); len(names) != 1 || names[0] != readerName || server.toolLists.Load() != 0 {
		t.Fatalf("工具 %v，向沒有工具的 Server 查詢了 %d 次", names, server.toolLists.Load())
	}
	definition, err := manager.ResolveDefinition(t.Context(), domain.Session{}, readerName)
	if err != nil || !definition.ReadOnly || !definition.RequiresPermission {
		t.Fatalf("定義 %+v %v", definition, err)
	}
	list := run(t, manager, readerName, nil)
	for _, want := range []string{"report://daily — 每日報表（text/markdown，42 bytes）：昨日產量 與異常", "report://chart.png\n", "lot://{id} — lot：批次"} {
		if !strings.Contains(list.Content, want) {
			t.Errorf("清單缺少 %q：\n%s", want, list.Content)
		}
	}
	if list.IsError || len(list.Content) > 1200 {
		t.Errorf("清單 %d bytes，錯誤 %v", len(list.Content), list.IsError)
	}
	if got := run(t, manager, readerName, map[string]any{"uri": " report://daily "}); got.IsError || got.Content != "產量 1,024 片" {
		t.Errorf("讀取結果 %+v", got)
	}
	if got := run(t, manager, readerName, map[string]any{"uri": "lot://A1"}); got.Content != "批次 lot://A1" {
		t.Errorf("範本讀取結果 %+v", got)
	}
	if got := run(t, manager, readerName, map[string]any{"uri": "report://chart.png"}); len(got.Images) != 1 || string(got.Images[0]) != string(image) || !strings.Contains(got.Content, "application/zip，2 bytes") {
		t.Errorf("二進位內容 %+v", got)
	}
	missing := run(t, manager, readerName, map[string]any{"uri": "report://missing"})
	if !missing.IsError || domain.ToolExecutionState(missing.Details) != domain.ToolFailed || !strings.Contains(missing.Content, "省略 uri") {
		t.Errorf("不存在的 URI：%+v", missing)
	}
	if got := run(t, manager, readerName, map[string]any{"uri": "report://daily"}); got.IsError || server.connections.Load() != 1 {
		t.Errorf("讀錯 URI 之後：%+v，連線 %d 次", got, server.connections.Load())
	}
}

// 清單分頁時可以繼續往下列。
func TestResourceListContinues(t *testing.T) {
	server := newResourceServer(t, &mcp.ServerOptions{PageSize: 1})
	server.addReport()
	server.AddResource(&mcp.Resource{URI: "report://weekly", Name: "weekly"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "report://weekly"}}}, nil
	})
	server.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "lot://{id}", Name: "lot"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return nil, nil
	})
	manager := newTestManager(t, server.config)
	toolNames(t, manager)
	first := run(t, manager, readerName, nil).Content
	_, rest, found := strings.Cut(first, "cursor=")
	if !found || strings.Contains(first, "weekly") {
		t.Fatalf("第一頁 %q", first)
	}
	second := run(t, manager, readerName, map[string]any{"cursor": strings.Fields(rest)[0]}).Content
	if !strings.Contains(second, "report://weekly") || strings.Contains(second, "cursor=") || !strings.Contains(first, "lot://") || strings.Contains(second, "lot://") {
		t.Errorf("第二頁 %q", second)
	}
	if got := run(t, manager, readerName, map[string]any{"uri": "report://weekly"}); got.IsError || !strings.Contains(got.Content, "沒有內容") {
		t.Errorf("空的資源 %+v", got)
	}
}

// 每個工具都會進入每一次請求：沒有資源、或使用者只挑了其他工具時不公開。
func TestResourceToolIsOnlyOfferedWhenUseful(t *testing.T) {
	empty := newResourceServer(t, &mcp.ServerOptions{HasResources: true})
	mcp.AddTool(empty.Server, &mcp.Tool{Name: "echo"}, func(context.Context, *mcp.CallToolRequest, echoInput) (*mcp.CallToolResult, any, error) {
		return nil, nil, nil
	})
	if names := toolNames(t, newTestManager(t, empty.config)); len(names) != 1 || names[0] != "mcp__docs__echo" {
		t.Errorf("沒有資源時的工具 %v", names)
	}
	templated := newResourceServer(t, nil)
	templated.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "lot://{id}", Name: "lot"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) { return nil, nil })
	if names := toolNames(t, newTestManager(t, templated.config)); len(names) != 1 || names[0] != readerName {
		t.Errorf("只有範本時的工具 %v", names)
	}
	limited := newResourceServer(t, nil)
	limited.addReport()
	limited.addLinkTool("report://daily")
	limited.config.EnabledTools = []string{"find"}
	manager := newTestManager(t, limited.config)
	if names := toolNames(t, manager); len(names) != 1 || names[0] != "mcp__docs__find" {
		t.Errorf("限定工具時 %v", names)
	}
	if available := manager.Statuses()[0].AvailableTools; len(available) != 2 {
		t.Errorf("管理介面可挑選 %v", available)
	}
	if got := run(t, manager, "mcp__docs__find", nil); strings.Contains(got.Content, "讀取") {
		t.Errorf("提示了未公開的工具：%s", got.Content)
	}
	if names := toolNames(t, manager); len(names) != 1 || manager.state("docs").toolsDirty || limited.toolLists.Load() != 1 {
		t.Errorf("連結讓未允許的工具公開：%v，查詢工具 %d 次", names, limited.toolLists.Load())
	}
}

// 工具回傳的連結說明如何讀取；資源不在清單中時，看到連結之後才加入讀取工具，且只重新整理一次。
func TestResourceLinksCanBeFollowed(t *testing.T) {
	server := newResourceServer(t, nil)
	server.addReport()
	server.addLinkTool("report://daily")
	manager := newTestManager(t, server.config)
	toolNames(t, manager)
	got := run(t, manager, "mcp__docs__find", nil).Content
	if !strings.Contains(got, "report://daily — 結果（text/plain，9 bytes）") || strings.Count(got, readerName) != 1 {
		t.Errorf("連結說明 %q", got)
	}

	unlisted := newResourceServer(t, &mcp.ServerOptions{HasResources: true})
	unlisted.addLinkTool("tmp://1")
	manager = newTestManager(t, unlisted.config)
	if names := toolNames(t, manager); len(names) != 1 {
		t.Fatalf("一開始的工具 %v", names)
	}
	run(t, manager, "mcp__docs__find", nil)
	if names := toolNames(t, manager); len(names) != 2 || names[1] != readerName {
		t.Errorf("看到連結之後的工具 %v", names)
	}
	run(t, manager, "mcp__docs__find", nil)
	if state := manager.state("docs"); state.toolsDirty {
		t.Error("每次看到連結都重新整理目錄")
	}
}
