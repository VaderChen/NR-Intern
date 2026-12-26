package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCachePointsOnlyForRecentOfficialModels(t *testing.T) {
	official, err := New(Config{BaseURL: "https://api.openai.com/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	compatible, err := New(Config{BaseURL: "https://example.test/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	claude, err := New(Config{BaseURL: "https://api.openai.com/v1", UseClaude: true, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]bool{
		"gpt-5.6": true, "gpt-5.6-sol": true, "GPT-6": true, "gpt-6.2-sol": true, "gpt-5.10": true, "gpt-10-mini": true,
		"gpt-5.5": false, "gpt-5.5-pro": false, "gpt-5": false, "gpt-5-2025-08-07": false, "gpt-4.1": false, "gpt-4o": false, "gpt-oss-120b": false, "o3": false, "ft:gpt-6.2:org": false, "my-gpt-6.2": false, "": false,
	} {
		key := "ses_1"
		if want {
			key = "" // 新模型的不同鍵各自獨立，不同對話無法共用固定開頭
		}
		if official.marksCachePoints(model) != want || official.promptCacheKey(" ses_1 ", model) != key {
			t.Errorf("%q：快取點 %v，鍵 %q", model, official.marksCachePoints(model), official.promptCacheKey(" ses_1 ", model))
		}
		if compatible.marksCachePoints(model) || compatible.promptCacheKey("ses_1", model) != "" || claude.marksCachePoints(model) || claude.promptCacheKey("ses_1", model) != "" {
			t.Errorf("%q：相容服務或 Claude 收到了 OpenAI 專用欄位", model)
		}
	}
}

// 快取點只標在固定指示的結尾；歷史改變或換成新對話時，標示以前的內容逐位元組相同。被拒收時改回原本的格式並記住。
func TestCachePointFollowsFixedInstructions(t *testing.T) {
	for _, protocol := range []string{"chat", "responses"} {
		for _, rejection := range []string{"", "param", "message"} {
			t.Run(protocol+"/"+rejection, func(t *testing.T) {
				var bodies []string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					data, _ := io.ReadAll(r.Body)
					bodies = append(bodies, string(data))
					if rejection != "" && strings.Contains(string(data), cacheBreakpointField) {
						failure := map[string]any{"type": "invalid_request_error", "message": "Unknown parameter: 'prompt_cache_breakpoint'."}
						if rejection == "param" {
							position := "messages[2].content"
							if protocol == "responses" {
								position = "input[0].content"
							}
							failure = map[string]any{"type": "invalid_request_error", "message": "Invalid type.", "param": position}
						}
						w.WriteHeader(http.StatusBadRequest)
						_ = json.NewEncoder(w).Encode(map[string]any{"error": failure})
						return
					}
					if protocol == "responses" {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"好\"}]}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n")
						return
					}
					_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"好"},"finish_reason":"stop"}]}`)
				}))
				defer server.Close()
				m, err := New(Config{BaseURL: server.URL + "/v1", UseResponses: protocol == "responses", DisableStreaming: protocol == "chat", APIKey: "synthetic", Model: "gpt-6.2-sol", MaxAttempts: 1})
				if err != nil {
					t.Fatal(err)
				}
				m.officialOpenAI = true
				send := func(session, text string) string {
					t.Helper()
					before := len(bodies)
					request := domain.ModelRequest{SessionID: session, SystemPrompt: "系統 <b>", HostPrompt: "環境", PhasePrompt: "階段", ContextPrompt: "情境 " + text, Tools: trickyTools(),
						History: []domain.Message{{Role: "user", Content: text}}}
					if _, err := m.Stream(context.Background(), request, nil); err != nil {
						t.Fatal(err)
					}
					if len(bodies)-before > 2 {
						t.Fatalf("送出 %d 次", len(bodies)-before)
					}
					return bodies[len(bodies)-1]
				}
				first, second := send("ses_1", "第一段"), send("ses_2", "壓縮後完全不同的歷史")
				if strings.Contains(first+second, "prompt_cache_key") || strings.Contains(first+second, "ses_") {
					t.Fatal("新模型不應以 Session 區隔快取")
				}
				if rejection != "" {
					if len(bodies) != 3 || strings.Contains(first+second, cacheBreakpointField) {
						t.Fatalf("拒收後應重送一次並記住：共 %d 次\n%s", len(bodies), second)
					}
					if protocol == "responses" && !strings.Contains(second, `"instructions":"系統`) {
						t.Fatalf("拒收後應還原固定指示：%s", second)
					}
					return
				}
				marker := `,"prompt_cache_breakpoint":{"mode":"explicit"}}]}`
				if len(bodies) != 2 || strings.Count(first, cacheBreakpointField) != 1 || strings.Count(second, cacheBreakpointField) != 1 {
					t.Fatalf("快取點數量不符：%s", first)
				}
				head, _, _ := strings.Cut(first, marker)
				if other, _, _ := strings.Cut(second, marker); head != other || !strings.Contains(head, "階段") || strings.Contains(head, "情境") || strings.Contains(head, "第一段") {
					t.Fatalf("快取點之前的內容不固定：\n%s\n%s", head, other)
				}
				if protocol == "responses" && strings.Contains(first, `"instructions"`) {
					t.Fatal("固定指示重複送出")
				}
				if !json.Valid([]byte(first)) {
					t.Fatal("本文不是合法 JSON")
				}
			})
		}
	}
}

// 與快取點無關的錯誤照常回報，不能因此停用標示。
func TestUnrelatedErrorsKeepCachePoints(t *testing.T) {
	m, err := New(Config{BaseURL: "https://api.openai.com/v1", Model: "gpt-6"})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []error{
		&ProviderError{StatusCode: 400, Param: "messages[5].content", Message: "Invalid type."},
		&ProviderError{StatusCode: 400, Param: "tools[1]", Message: "Invalid schema."},
		&ProviderError{StatusCode: 500, Param: "messages[1]", Message: cacheBreakpointField},
		fmt.Errorf("%s", cacheBreakpointField),
	} {
		if m.rejectCachePoints(value, "gpt-6", []string{"messages[1]"}) {
			t.Errorf("誤判為拒收：%v", value)
		}
	}
	if !m.marksCachePoints("gpt-6") || !m.rejectCachePoints(&ProviderError{StatusCode: 400, Param: "messages[1].content[0]"}, "gpt-6", []string{"messages[1]"}) || m.marksCachePoints("gpt-6") {
		t.Error("拒收後應停用標示")
	}
}

// ChatGPT 登入使用的後端沒有公開這些欄位，請求格式維持不變。
func TestChatGPTBackendKeepsSessionKey(t *testing.T) {
	if isOfficialOpenAI(CodexResponsesEndpoint) {
		t.Fatal("ChatGPT 後端不是公開的 OpenAI API")
	}
	m := &Model{useResponses: true, authMode: "oauth", officialOpenAI: isOfficialOpenAI(CodexResponsesEndpoint)}
	if m.marksCachePoints("gpt-6.2-sol") || m.choosesCachePoints("gpt-6.2-sol") {
		t.Fatal("不應改變 ChatGPT 後端的請求")
	}
}
