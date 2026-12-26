//go:build !windows

package bootstrap

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 從設定檔到模型收到的內容：執行前的檢查擋下一個呼叫，執行後的檢查替另一個呼叫補充說明。
func TestToolHooksFromTheConfigFile(t *testing.T) {
	ctx, provider := context.Background(), newFakeProvider(t)
	for index, path := range []string{"blocked", "."} {
		provider.replies = append(provider.replies, fmt.Sprintf(`{"model":"test","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_%d","type":"function","function":{"name":"directory_list","arguments":"{\"path\":\"%s\"}"}}]},"finish_reason":"tool_calls"}]}`, index, path))
	}
	directory := t.TempDir()
	content, err := json.Marshal(map[string]any{
		"data_dir": directory, "ram_disk": map[string]any{"enabled": false}, "tool_call_mode": "native", "default_provider_id": "fake",
		"providers": map[string]any{"fake": map[string]any{"type": "openai-compatible", "openai_compatible": map[string]any{
			"base_url": provider.server.URL, "model": "test-model", "disable_streaming": true}}},
		"tool_hooks": []map[string]any{
			{"event": "before_tool", "tools": []string{"directory_*"}, "command": []string{"/bin/sh", "-c", `case "$(cat)" in *blocked*) echo 不可讀取這裡 >&2; exit 2;; esac`}},
			{"event": "after_tool", "command": []string{"/bin/sh", "-c", "echo 已檢查"}, "timeout_seconds": 5},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "config.json")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := Build(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(ctx) })
	workspace, err := runtime.Application.CreateWorkspace(ctx, domain.CreateWorkspaceInput{Name: "測試", ProviderIDs: []string{"fake"}, DefaultProviderID: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := runtime.Application.CreateSession(ctx, "general-agent", domain.CreateSessionInput{Title: "測試", WorkspaceID: workspace.ID})
	if err != nil {
		t.Fatal(err)
	}
	run, err := runtime.Application.StartRun(ctx, domain.RunInput{SessionID: session.ID, UserInput: "列出檔案"})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if run, err = runtime.Application.WaitRun(waitCtx, run.ID, 0, nil); err != nil || run.Status != domain.RunStatusCompleted {
		t.Fatalf("%s %+v %v", run.Status, run.Error, err)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	// 被擋下的呼叫屬於沒有解決的失敗，模型宣稱完成後會再確認一次。
	if len(provider.requests) != 4 {
		t.Fatalf("模型收到 %d 次請求", len(provider.requests))
	}
	results := map[string]string{}
	for _, message := range provider.requests[2].Messages {
		if message["role"] == "tool" {
			results[fmt.Sprint(message["tool_call_id"])] = fmt.Sprint(message["content"])
		}
	}
	if got := results["call_0"]; !strings.Contains(got, "不允許這次操作。原因：不可讀取這裡") || strings.Contains(got, "已檢查") {
		t.Errorf("擋下的呼叫：%s", got)
	}
	if got := results["call_1"]; !strings.Contains(got, "[檢查程式]\n已檢查") || strings.Contains(got, "不允許") {
		t.Errorf("執行過的呼叫：%s", got)
	}
}

// 結束前的檢查不合格時，模型收到原因並繼續處理；合格後才結束。
func TestBeforeFinishHookFromTheConfigFile(t *testing.T) {
	ctx, provider := context.Background(), newFakeProvider(t)
	list := `{"model":"test","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_%d","type":"function","function":{"name":"directory_list","arguments":"{\"path\":\".\"}"}}]},"finish_reason":"tool_calls"}]}`
	say := `{"model":"test","choices":[{"message":{"role":"assistant","content":"%s"},"finish_reason":"stop"}]}`
	provider.replies = append(provider.replies, fmt.Sprintf(list, 1), fmt.Sprintf(say, "第一次回答"), fmt.Sprintf(list, 2), fmt.Sprintf(say, "第二次回答"))
	directory := t.TempDir()
	marker := filepath.Join(directory, "checked")
	content, err := json.Marshal(map[string]any{
		"data_dir": directory, "ram_disk": map[string]any{"enabled": false}, "tool_call_mode": "native", "default_provider_id": "fake",
		"providers": map[string]any{"fake": map[string]any{"type": "openai-compatible", "openai_compatible": map[string]any{
			"base_url": provider.server.URL, "model": "test-model", "disable_streaming": true}}},
		"tool_hooks": []map[string]any{{
			"event": "before_finish", "tools": []string{"directory_*"}, "timeout_seconds": 300,
			"command": []string{"/bin/sh", "-c", `[ -e "$0" ] && exit 0; touch "$0"; echo 缺少測試 >&2; exit 2`, marker},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "config.json")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := Build(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(ctx) })
	workspace, err := runtime.Application.CreateWorkspace(ctx, domain.CreateWorkspaceInput{Name: "測試", ProviderIDs: []string{"fake"}, DefaultProviderID: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := runtime.Application.CreateSession(ctx, "general-agent", domain.CreateSessionInput{Title: "測試", WorkspaceID: workspace.ID})
	if err != nil {
		t.Fatal(err)
	}
	run, err := runtime.Application.StartRun(ctx, domain.RunInput{SessionID: session.ID, UserInput: "列出檔案"})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if run, err = runtime.Application.WaitRun(waitCtx, run.ID, 0, nil); err != nil || run.Status != domain.RunStatusCompleted {
		t.Fatalf("%s %+v %v", run.Status, run.Error, err)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.requests) != 4 || run.Result.Message.Content != "第二次回答" {
		t.Fatalf("模型收到 %d 次請求，回答 %q", len(provider.requests), run.Result.Message.Content)
	}
	if check := run.Result.Completion.FinishCheck; check == nil || check.Status != domain.FinishCheckPassed || check.Objections != 1 {
		t.Errorf("判定 %+v", check)
	}
	third := provider.requests[2].Messages
	if last := fmt.Sprint(third[len(third)-1]["content"]); !strings.Contains(last, "缺少測試") {
		t.Errorf("模型沒有收到原因：%s", last)
	}
}

// 設定錯誤時必須無法啟動；略過會讓使用者以為檢查已經生效。
func TestInvalidToolHookStopsStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tool_hooks":[{"event":"before_tool","command":["check.sh"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigForData(path, t.TempDir()); err == nil || !strings.Contains(err.Error(), "tool_hooks[0]") {
		t.Fatalf("應拒絕相對路徑：%v", err)
	}
}
