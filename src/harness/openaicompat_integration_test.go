package harness_test

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/adapters/openaicompat"
	"AgenticService/src/domain"
	"AgenticService/src/harness"
	"AgenticService/src/tools"
	nativefiles "AgenticService/src/tools/native/files"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestOpenAICompatibleHarnessExecutesInstructionToolLoop 驗證不依賴 Provider
// tool_calls：模型輸出 JSON 指令、Harness 執行原生工具、以文字結果送回模型，
// 最後才產生使用者答案。
func TestOpenAICompatibleHarnessExecutesInstructionToolLoop(t *testing.T) {
	testOpenAICompatibleInstructionToolLoop(t, harness.ToolCallModeInstruction, "")
}

func TestOpenAICompatibleHarnessFallsBackToInstructionTools(t *testing.T) {
	for _, effort := range []string{domain.ThinkingModeHigh, domain.ThinkingModeNone} {
		t.Run(effort, func(t *testing.T) {
			testOpenAICompatibleInstructionToolLoop(t, harness.ToolCallModeNative, effort)
		})
	}
}

func testOpenAICompatibleInstructionToolLoop(t *testing.T, mode harness.ToolCallMode, effort string) {
	t.Helper()
	var requests atomic.Int32
	var nativeRequests atomic.Int32
	wantEffort := effort
	if effort == domain.ThinkingModeNone {
		wantEffort = ""
	}
	provider := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		defer request.Body.Close()
		if request.URL.Path != "/v1/chat/completions" {
			t.Errorf("意外的請求路徑 %s", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		var payload struct {
			Messages        []map[string]any `json:"messages"`
			Tools           []map[string]any `json:"tools"`
			ToolChoice      string           `json:"tool_choice"`
			ReasoningEffort string           `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		if len(payload.Tools) > 0 {
			call := nativeRequests.Add(1)
			if mode != harness.ToolCallModeNative || call > 2 {
				t.Errorf("第 %d 次原生工具請求超出預期", call)
			}
			want := effort
			if call == 2 {
				want = domain.ThinkingModeNone
				if effort == domain.ThinkingModeNone {
					want = ""
				}
			}
			if payload.ReasoningEffort != want {
				t.Errorf("原生工具請求 %d 的 Thinking = %q，預期 %q", call, payload.ReasoningEffort, want)
			}
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusBadRequest)
			if payload.ReasoningEffort == domain.ThinkingModeNone {
				_, _ = fmt.Fprint(writer, `{"error":{"code":"unsupported_value","param":"reasoning_effort","message":"Unsupported value: 'reasoning_effort' does not support 'none' with this model. Supported values are: 'low', 'medium', 'high', and 'xhigh'."}}`)
				return
			}
			_, _ = fmt.Fprint(writer, `{"error":{"code":"invalid_request_error","param":"reasoning_effort","message":"Function tools with reasoning_effort are not supported for test-model in /v1/chat/completions. To use function tools, use /v1/responses or set reasoning_effort to 'none'."}}`)
			return
		}
		if payload.ToolChoice != "" || payload.ReasoningEffort != wantEffort {
			t.Errorf("文字工具請求的工具選擇 = %q，Thinking = %q，預期 Thinking = %q", payload.ToolChoice, payload.ReasoningEffort, wantEffort)
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		turn := requests.Add(1)
		if turn == 1 {
			_, _ = fmt.Fprint(writer, "data: {\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"type\\\":\\\"tool_use\\\",\\\"tool\\\":\\\"directory_list\\\",\\\"input\\\":{\\\"path\\\":\\\".\\\"}}\"}}]}\n\n")
			_, _ = fmt.Fprint(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = fmt.Fprint(writer, "data: [DONE]\n\n")
			return
		}

		toolResult := ""
		finalizationPrompt := ""
		for _, message := range payload.Messages {
			if message["role"] == "user" && strings.Contains(fmt.Sprint(message["content"]), `"type":"tool_result"`) {
				toolResult = fmt.Sprint(message["content"])
			}
			if message["role"] == "system" && strings.Contains(fmt.Sprint(message["content"]), "收斂與最終回答階段") {
				finalizationPrompt = fmt.Sprint(message["content"])
			}
		}
		if !strings.Contains(toolResult, "target.txt") {
			http.Error(writer, "tool result was not returned to the model", http.StatusBadRequest)
			return
		}
		if !strings.Contains(finalizationPrompt, "不得揭露") {
			http.Error(writer, "finalization phase was not separated from the tool loop", http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprint(writer, "data: {\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"已找到 target.txt\"}}]}\n\n")
		_, _ = fmt.Fprint(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(writer, "data: [DONE]\n\n")
	}))
	defer provider.Close()

	model, err := openaicompat.New(openaicompat.Config{BaseURL: provider.URL + "/v1", Model: "test-model", MaxAttempts: 1})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	sessions, err := filestore.NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatalf("create session repository: %v", err)
	}
	session, err := sessions.Create(context.Background(), "agent_test", domain.CreateSessionInput{WorkspaceID: "workspace_test"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	workspaceRoot, _ := session.Metadata["workspace_root"].(string)
	if err := os.WriteFile(filepath.Join(workspaceRoot, "target.txt"), []byte("tool loop"), 0o600); err != nil {
		t.Fatalf("create sandbox fixture: %v", err)
	}
	registry, err := tools.NewRegistry(tools.RegistryConfig{}, nativefiles.NewDirectoryListTool(64*1024, 100))
	if err != nil {
		t.Fatalf("create native tool registry: %v", err)
	}
	runner := &harness.Runner{Model: model, Tools: registry, Sessions: sessions, ToolCallMode: mode}

	result, err := runner.Run(context.Background(), harness.Input{RunID: "run_integration", Session: session, UserInput: "請列出目前目錄", ThinkingMode: effort}, nil)
	if err != nil {
		t.Fatalf("run harness: %v", err)
	}
	if result.Message.Content != "已找到 target.txt" {
		t.Fatalf("answer = %q, want final answer after tool result", result.Message.Content)
	}
	if requests.Load() != 2 {
		t.Fatalf("provider requests = %d, want tool turn plus final-answer turn", requests.Load())
	}
	var wantNativeRequests int32
	if mode == harness.ToolCallModeNative {
		wantNativeRequests = 2
	}
	if nativeRequests.Load() != wantNativeRequests {
		t.Fatalf("原生請求數量 %d，預期 %d", nativeRequests.Load(), wantNativeRequests)
	}
	messages, err := sessions.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("list transcript: %v", err)
	}
	toolResults := 0
	for _, message := range messages {
		if message.Role == "tool" && strings.Contains(message.Content, "target.txt") {
			toolResults++
		}
	}
	if toolResults != 1 {
		t.Fatalf("記錄的工具結果數量 %d，預期 1", toolResults)
	}
}
