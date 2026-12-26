package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// resourceToolName 是讀取資源的工具在工具白名單中的名稱。它採用協定的方法名稱，不會與 Server 自己的工具混淆。
const resourceToolName = "resources/read"

const (
	resourceURIArgument    = "uri"
	resourceCursorArgument = "cursor"
	// maxResourceDescription 限制清單中每一項說明的長度，避免只為了找 URI 就佔滿上下文。
	maxResourceDescription = 200
)

// resourceTool 是讀取 Server 資源的工具。
//
// 工具可以只回傳資源的連結，Server 也可以把文件放在資源而不是工具裡；少了這個工具，模型看得到 URI 卻無法讀取。
// 工具定義會進入每一次請求，因此只有 Server 確實提供資源時才公開。
func resourceTool() *mcp.Tool {
	return &mcp.Tool{
		Name: resourceToolName, Title: "讀取 MCP 資源",
		Description: "讀取這個 MCP Server 的資源，例如其他工具結果中的 MCP Resource。省略 uri 時列出可讀取的資源。",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			resourceURIArgument:    map[string]any{"type": "string", "description": "資源的完整 URI。"},
			resourceCursorArgument: map[string]any{"type": "string", "description": "列出下一頁時，帶入上一頁提供的 cursor。"},
		}},
	}
}

// offersResources 判斷 Server 是否真的有資源可讀。許多 Server 框架一律宣告支援資源，實際上一項也沒有。
// 工具曾回傳資源連結（linked）就代表有，不必出現在清單中。
func offersResources(ctx context.Context, session *mcp.ClientSession, linked bool) bool {
	if !declaresResources(session) {
		return false
	}
	if linked {
		return true
	}
	// 資源是選用功能，查詢失敗不影響工具目錄。
	if result, err := session.ListResources(ctx, &mcp.ListResourcesParams{}); err == nil && len(result.Resources) > 0 {
		return true
	}
	result, err := session.ListResourceTemplates(ctx, &mcp.ListResourceTemplatesParams{})
	return err == nil && len(result.ResourceTemplates) > 0
}

func declaresResources(session *mcp.ClientSession) bool {
	initialize := session.InitializeResult()
	return initialize != nil && initialize.Capabilities != nil && initialize.Capabilities.Resources != nil
}

// invokeTool 送出一次呼叫。讀取資源與一般工具共用逾時、重試與結果格式。
func invokeTool(ctx context.Context, session *mcp.ClientSession, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	if params.Name != resourceToolName {
		return session.CallTool(ctx, params)
	}
	arguments, _ := params.Arguments.(map[string]any)
	uri, _ := arguments[resourceURIArgument].(string)
	cursor, _ := arguments[resourceCursorArgument].(string)
	var result *mcp.CallToolResult
	var err error
	if uri = strings.TrimSpace(uri); uri != "" {
		result, err = readResource(ctx, session, uri)
	} else {
		result, err = listResources(ctx, session, cursor)
	}
	// Server 的明確答覆（例如 URI 不存在）代表連線正常，交由模型修正，不必中斷連線。
	var answer *jsonrpc.Error
	if errors.As(err, &answer) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{
			Text: "MCP 資源讀取失敗：" + answer.Message + "。省略 uri 可列出可讀取的資源。",
		}}}, nil
	}
	return result, err
}

func readResource(ctx context.Context, session *mcp.ClientSession, uri string) (*mcp.CallToolResult, error) {
	value, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, err
	}
	if value.NeedsInput() {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "這項 MCP 資源需要額外輸入才能讀取，目前不支援。"}}}, nil
	}
	result := &mcp.CallToolResult{}
	for _, content := range value.Contents {
		switch {
		case content == nil:
		case content.Text != "":
			result.Content = append(result.Content, &mcp.TextContent{Text: content.Text})
		case strings.HasPrefix(content.MIMEType, "image/") && len(content.Blob) > 0:
			result.Content = append(result.Content, &mcp.ImageContent{MIMEType: content.MIMEType, Data: content.Blob})
		case len(content.Blob) > 0:
			result.Content = append(result.Content, &mcp.TextContent{Text: fmt.Sprintf("[二進位資源：%s，%s，%d bytes，無法以文字顯示]", content.URI, content.MIMEType, len(content.Blob))})
		}
	}
	if len(result.Content) == 0 {
		result.Content = []mcp.Content{&mcp.TextContent{Text: "這項 MCP 資源沒有內容。"}}
	}
	return result, nil
}

func listResources(ctx context.Context, session *mcp.ClientSession, cursor string) (*mcp.CallToolResult, error) {
	page, err := session.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
	if err != nil && !isUnsupportedMCPMethod(err) {
		return nil, err
	}
	lines := []string{}
	if err == nil {
		for _, value := range page.Resources {
			if value != nil {
				lines = append(lines, describeResource(value.URI, value.Name, value.Title, value.MIMEType, value.Description, value.Size))
			}
		}
	}
	if cursor == "" {
		// 範本不分頁顯示：數量少，且只用來說明 URI 的格式。
		templates, templateErr := session.ListResourceTemplates(ctx, &mcp.ListResourceTemplatesParams{})
		if templateErr == nil && len(templates.ResourceTemplates) > 0 {
			lines = append(lines, "URI 範本（將大括號內的部分換成實際的值）：")
			for _, value := range templates.ResourceTemplates {
				if value != nil {
					lines = append(lines, describeResource(value.URITemplate, value.Name, value.Title, value.MIMEType, value.Description, 0))
				}
			}
		}
	}
	if err == nil && page.NextCursor != "" {
		lines = append(lines, "還有更多資源，帶入 cursor="+page.NextCursor+" 可列出下一頁。")
	}
	if len(lines) == 0 {
		lines = append(lines, "這個 MCP Server 沒有列出任何資源。")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Join(lines, "\n")}}}, nil
}

// describeResource 以一行說明一項資源；名稱與 URI 重複時不再列出。
func describeResource(uri, name, title, mimeType, description string, size int64) string {
	line := uri
	if title = strings.TrimSpace(title); title == "" {
		title = strings.TrimSpace(name)
	}
	if title != "" && title != uri && title != path.Base(uri) {
		line += " — " + title
	}
	details := []string{}
	if mimeType != "" {
		details = append(details, mimeType)
	}
	if size > 0 {
		details = append(details, fmt.Sprintf("%d bytes", size))
	}
	if len(details) > 0 {
		line += "（" + strings.Join(details, "，") + "）"
	}
	if description = strings.Join(strings.Fields(description), " "); description != "" {
		if short := []rune(description); len(short) > maxResourceDescription {
			description = string(short[:maxResourceDescription]) + "…"
		}
		line += "：" + description
	}
	return line
}

// describeResourceLink 說明工具結果中的資源連結；reader 是可以讀取它的工具，沒有時留空。
func describeResourceLink(link *mcp.ResourceLink, reader string) string {
	size := int64(0)
	if link.Size != nil {
		size = *link.Size
	}
	text := "MCP Resource：" + describeResource(link.URI, link.Name, link.Title, link.MIMEType, link.Description, size)
	if reader != "" {
		text += "\n需要內容時，以 " + reader + " 讀取。"
	}
	return text
}

// resourceReader 回傳目前公開的資源讀取工具。Server 回傳了連結，工具卻尚未公開時，標記為下次更新目錄時加入。
func (m *Manager) resourceReader(state *serverState) string {
	state.mu.Lock()
	defer state.mu.Unlock()
	for name, tool := range state.tools {
		if tool.remoteName == resourceToolName {
			return name
		}
	}
	if state.session != nil && declaresResources(state.session) && state.config.ToolEnabled(resourceToolName) {
		state.resourceLinked, state.toolsDirty = true, true
	}
	return ""
}
