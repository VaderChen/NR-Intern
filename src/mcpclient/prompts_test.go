package mcpclient

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (s *resourceServer) addPrompt(prompt *mcp.Prompt, messages ...*mcp.PromptMessage) {
	s.AddPrompt(prompt, func(_ context.Context, request *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		if request.Params.Arguments["line"] == "bad" {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "沒有這條產線"}
		}
		if len(messages) > 0 {
			return &mcp.GetPromptResult{Messages: messages}, nil
		}
		return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "檢查 " + request.Params.Arguments["line"] + " 的產量"}}}}, nil
	})
}

func promptManager(t *testing.T, limit int, configs ...ServerConfig) *Manager {
	t.Helper()
	manager, err := New(configs, "test", "test", limit, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

func TestPromptsAreListedForTheUserOnly(t *testing.T) {
	server := newResourceServer(t, nil)
	server.config.DisplayName = "生產系統"
	server.addPrompt(&mcp.Prompt{Name: "daily", Title: "每日檢查", Description: " 檢查產量 ", Arguments: []*mcp.PromptArgument{{Name: "line", Title: "產線", Required: true}, {Name: "date"}}})
	disabled := newResourceServer(t, nil)
	disabled.addPrompt(&mcp.Prompt{Name: "hidden"})
	disabled.config.ID, disabled.config.Enabled = "off", false
	plain := newResourceServer(t, nil)
	plain.config.ID = "plain"
	manager := promptManager(t, 0, server.config, disabled.config, plain.config)

	want := domain.MCPPrompt{ServerID: "docs", ServerName: "生產系統", Name: "daily", Title: "每日檢查", Description: "檢查產量",
		Arguments: []domain.MCPPromptArgument{{Name: "line", Title: "產線", Required: true}, {Name: "date"}}}
	if got := manager.Prompts(context.Background()); len(got) != 1 || fmt.Sprint(got[0]) != fmt.Sprint(want) {
		t.Errorf("%+v", got)
	}
	if disabled.connections.Load() != 0 {
		t.Error("停用的 Server 不可連線")
	}
	if server.promptLists.Load() != 1 || plain.promptLists.Load() != 0 {
		t.Error("沒有宣告提示範本的 Server 不必查詢")
	}
	// 範本進入工具目錄會佔用每一次請求的上下文，並改變提示快取的前綴。
	for _, name := range toolNames(t, manager) {
		if strings.Contains(name, "daily") || strings.Contains(name, "prompt") {
			t.Errorf("範本不可出現在工具目錄：%s", name)
		}
	}
}

// 連不上的 Server 不可拖住選單，也不可讓其他 Server 的範本消失。
func TestPromptsSkipFailedServers(t *testing.T) {
	server := newResourceServer(t, nil)
	server.addPrompt(&mcp.Prompt{Name: "daily"})
	var attempts atomic.Int64
	failing := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		http.Error(writer, "故障", http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	broken := ServerConfig{ID: "broken", Enabled: true, Transport: TransportStreamableHTTP, URL: failing.URL}
	manager := promptManager(t, 0, broken, server.config)
	if got := manager.Prompts(context.Background()); len(got) != 1 || got[0].Name != "daily" {
		t.Fatalf("%+v", got)
	}
	before := attempts.Load()
	if got := manager.Prompts(context.Background()); len(got) != 1 || before == 0 || attempts.Load() != before {
		t.Errorf("%+v，重新連線 %d 次", got, attempts.Load()-before)
	}
	if status := manager.state("broken").status; status != "error" {
		t.Errorf("狀態 %s", status)
	}
}

func TestPromptReturnsEditableText(t *testing.T) {
	server := newResourceServer(t, nil)
	server.addPrompt(&mcp.Prompt{Name: "daily"})
	text := func(role mcp.Role, value string) *mcp.PromptMessage {
		return &mcp.PromptMessage{Role: role, Content: &mcp.TextContent{Text: value}}
	}
	server.addPrompt(&mcp.Prompt{Name: "steps"}, text("user", "先讀取報表\n"), text("user", " "), text("user", "再整理異常"),
		&mcp.PromptMessage{Role: "user", Content: &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "report://a", Text: "產量 1,024 片"}}},
		&mcp.PromptMessage{Role: "user", Content: &mcp.ImageContent{MIMEType: "image/png", Data: []byte("x")}})
	server.addPrompt(&mcp.Prompt{Name: "example"}, text("user", "問題"), text("assistant", "範例回答"))
	server.addPrompt(&mcp.Prompt{Name: "blank"}, text("user", " "))
	server.addPrompt(&mcp.Prompt{Name: "long"}, text("user", strings.Repeat("長", 1000)))
	manager := promptManager(t, 600, server.config)
	for _, test := range []struct {
		name, want string
		arguments  map[string]string
	}{
		{name: "daily", arguments: map[string]string{"line": "A 線"}, want: "檢查 A 線 的產量"},
		{name: "steps", want: "先讀取報表\n\n再整理異常\n\n產量 1,024 片\n\n[image: image/png]"},
		{name: "example", want: "User:\n問題\n\nAssistant:\n範例回答"},
	} {
		if got, err := manager.Prompt(context.Background(), "docs", test.name, test.arguments); err != nil || got != test.want {
			t.Errorf("%s：%q %v", test.name, got, err)
		}
	}
	if got, err := manager.Prompt(context.Background(), "docs", "long", nil); err != nil || len(got) > 700 || !strings.Contains(got, "已截斷") {
		t.Errorf("長度 %d %v", len(got), err)
	}
	for name, test := range map[string]struct {
		server, prompt string
		arguments      map[string]string
		kind           error
		message        string
	}{
		"沒有這個 Server": {server: "none", prompt: "daily", kind: domain.ErrNotFound},
		"沒有名稱":        {server: "docs", kind: domain.ErrInvalidInput},
		"Server 拒絕參數": {server: "docs", prompt: "daily", arguments: map[string]string{"line": "bad"}, kind: domain.ErrInvalidInput, message: "沒有這條產線"},
		"沒有這個範本":      {server: "docs", prompt: "none", kind: domain.ErrInvalidInput},
		"沒有文字":        {server: "docs", prompt: "blank", kind: domain.ErrInvalidInput},
	} {
		if _, err := manager.Prompt(context.Background(), test.server, test.prompt, test.arguments); !errors.Is(err, test.kind) || !strings.Contains(err.Error(), test.message) {
			t.Errorf("%s：%v", name, err)
		}
	}
	if server.connections.Load() != 1 {
		t.Errorf("參數錯誤不可造成重新連線：%d", server.connections.Load())
	}
}
