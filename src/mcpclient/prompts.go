package mcpclient

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// maxPromptsPerServer 限制每個 Server 列出的數量，超過時選單已無法使用。
	maxPromptsPerServer = 200
	promptListTimeout   = 10 * time.Second
)

// Prompts 列出已啟用的 Server 提供的提示範本，依 Server ID 與 Server 回報的順序排列。
//
// 範本由使用者選用，不進入模型的工具目錄，因此不佔用上下文，也不影響提示快取。
// 連線失敗的 Server 不在這裡重試，否則每次開啟選單都要等它逾時。
func (m *Manager) Prompts(ctx context.Context) []domain.MCPPrompt {
	ctx, cancel := context.WithTimeout(ctx, promptListTimeout)
	defer cancel()
	states := m.states()
	results := make([][]domain.MCPPrompt, len(states))
	var group sync.WaitGroup
	for index, state := range states {
		state.mu.RLock()
		skip := !state.config.Enabled || state.status == "error"
		state.mu.RUnlock()
		if skip {
			continue
		}
		group.Go(func() {
			prompts, err := m.serverPrompts(ctx, state)
			if err != nil {
				m.logger.Warn("MCP prompt list failed", "mcp_server_id", stateID(state), "error", err)
			}
			results[index] = prompts
		})
	}
	group.Wait()
	all := []domain.MCPPrompt{}
	for _, prompts := range results {
		all = append(all, prompts...)
	}
	return all
}

func (m *Manager) serverPrompts(ctx context.Context, state *serverState) ([]domain.MCPPrompt, error) {
	session, config, err := m.promptSession(ctx, state)
	if err != nil || session == nil {
		return nil, err
	}
	name := strings.TrimSpace(config.DisplayName)
	if name == "" {
		name = config.ID
	}
	result := []domain.MCPPrompt{}
	for value, err := range session.Prompts(ctx, nil) {
		if err != nil {
			return result, err
		}
		if value == nil || strings.TrimSpace(value.Name) == "" {
			continue
		}
		prompt := domain.MCPPrompt{
			ServerID: config.ID, ServerName: name, Name: value.Name,
			Title: strings.TrimSpace(value.Title), Description: strings.TrimSpace(value.Description),
		}
		for _, argument := range value.Arguments {
			if argument != nil && argument.Name != "" {
				prompt.Arguments = append(prompt.Arguments, domain.MCPPromptArgument{
					Name: argument.Name, Title: strings.TrimSpace(argument.Title),
					Description: strings.TrimSpace(argument.Description), Required: argument.Required,
				})
			}
		}
		if result = append(result, prompt); len(result) == maxPromptsPerServer {
			break
		}
	}
	return result, nil
}

// promptSession 回傳可用的連線；Server 沒有宣告提示範本時為 nil。
func (m *Manager) promptSession(ctx context.Context, state *serverState) (*mcp.ClientSession, ServerConfig, error) {
	if err := m.ensureConnected(ctx, state, false); err != nil {
		return nil, ServerConfig{}, err
	}
	state.mu.RLock()
	defer state.mu.RUnlock()
	if state.session == nil {
		return nil, state.config, nil
	}
	initialize := state.session.InitializeResult()
	if initialize == nil || initialize.Capabilities == nil || initialize.Capabilities.Prompts == nil {
		return nil, state.config, nil
	}
	return state.session, state.config, nil
}

// Prompt 以參數取得一個提示範本的文字，供使用者檢視後再送出。
func (m *Manager) Prompt(ctx context.Context, serverID, name string, arguments map[string]string) (string, error) {
	state := m.state(strings.TrimSpace(serverID))
	if state == nil {
		return "", fmt.Errorf("%w: MCP Server %q", domain.ErrNotFound, serverID)
	}
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("%w: prompt name is required", domain.ErrInvalidInput)
	}
	state.mu.RLock()
	timeout := time.Duration(state.config.CallTimeoutSeconds) * time.Second
	state.mu.RUnlock()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	session, _, err := m.promptSession(ctx, state)
	if err != nil {
		return "", fmt.Errorf("%w: MCP Server %q 無法連線：%v", domain.ErrInvalidInput, serverID, err)
	}
	if session == nil {
		return "", fmt.Errorf("%w: MCP Server %q 沒有提供提示範本", domain.ErrNotFound, serverID)
	}
	result, err := session.GetPrompt(ctx, &mcp.GetPromptParams{Name: name, Arguments: arguments})
	// Server 的明確答覆（例如參數不正確）可以由使用者修正，與連線問題分開。
	var answer *jsonrpc.Error
	if errors.As(err, &answer) {
		return "", fmt.Errorf("%w: %s", domain.ErrInvalidInput, answer.Message)
	}
	if err != nil {
		return "", fmt.Errorf("%w: 無法取得提示範本：%v", domain.ErrInvalidInput, err)
	}
	if result.NeedsInput() {
		return "", fmt.Errorf("%w: 這個提示範本需要額外輸入，目前不支援", domain.ErrInvalidInput)
	}
	text := promptText(result.Messages)
	if text == "" {
		return "", fmt.Errorf("%w: 這個提示範本沒有文字內容", domain.ErrInvalidInput)
	}
	return truncateUTF8(text, m.maxOutputBytes), nil
}

// promptText 將範本的訊息合併成一段可以編輯的文字。只有使用者訊息時直接相接；
// 混有助理訊息時標示角色，否則看不出哪一段是範例回答。
func promptText(messages []*mcp.PromptMessage) string {
	mixed := false
	for _, message := range messages {
		mixed = mixed || message != nil && message.Role == "assistant"
	}
	parts := []string{}
	for _, message := range messages {
		if message == nil {
			continue
		}
		text := strings.TrimSpace(promptContent(message.Content))
		if text == "" {
			continue
		}
		if mixed {
			role := "User"
			if message.Role == "assistant" {
				role = "Assistant"
			}
			text = role + ":\n" + text
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n")
}

func promptContent(content mcp.Content) string {
	switch value := content.(type) {
	case *mcp.TextContent:
		return value.Text
	case *mcp.EmbeddedResource:
		if value.Resource == nil {
			return ""
		}
		if value.Resource.Text != "" {
			return value.Resource.Text
		}
		return "[" + value.Resource.URI + "]"
	case *mcp.ResourceLink:
		return "[" + value.URI + "]"
	case *mcp.ImageContent:
		return "[image: " + value.MIMEType + "]"
	case *mcp.AudioContent:
		return "[audio: " + value.MIMEType + "]"
	}
	return ""
}
