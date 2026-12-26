package bootstrap

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 舊版以嚴格模式讀取設定檔，多一個欄位就無法啟動；因此只有開啟時才寫入，而且要能讀回。
func TestSubtasksSettingIsWrittenOnlyWhenEnabled(t *testing.T) {
	config := DefaultConfig()
	config.DataDir = t.TempDir()
	if config.Subtasks {
		t.Fatal("子任務應預設關閉")
	}
	for _, enabled := range []bool{false, true, false} {
		settings := serviceSettingsFromConfig(config)
		settings.Subtasks = enabled
		if err := persistServiceSettings(config.DataDir, settings); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(config.DataDir, serviceSettingsFilename))
		if err != nil {
			t.Fatal(err)
		}
		if written := strings.Contains(string(data), "subtasks"); written != enabled {
			t.Errorf("開啟 = %v 時寫入欄位 = %v", enabled, written)
		}
		loaded := DefaultConfig()
		loaded.DataDir = config.DataDir
		if err := loadPersistedServiceSettings(&loaded); err != nil || loaded.Subtasks != enabled {
			t.Errorf("讀回 %v，應為 %v（%v）", loaded.Subtasks, enabled, err)
		}
	}
}

// 切換後下一個 Run 就會採用，重新啟動後沿用；以模型端實際收到的工具為準。
func TestSubtasksSettingAppliesToTheNextRun(t *testing.T) {
	ctx, provider := context.Background(), newFakeProvider(t)
	runtime := buildTestRuntime(t, provider, false, true)
	workspace, err := runtime.Application.CreateWorkspace(ctx, domain.CreateWorkspaceInput{Name: "測試", ProviderIDs: []string{"fake"}, DefaultProviderID: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	offered := func(runtime *Runtime) bool {
		t.Helper()
		session, err := runtime.Application.CreateSession(ctx, "general-agent", domain.CreateSessionInput{Title: "測試", WorkspaceID: workspace.ID})
		if err != nil {
			t.Fatal(err)
		}
		provider.mu.Lock()
		before := len(provider.requests)
		provider.mu.Unlock()
		if _, err := runtime.Application.StartRun(ctx, domain.RunInput{SessionID: session.ID, UserInput: "你好"}); err != nil {
			t.Fatal(err)
		}
		for range 500 {
			provider.mu.Lock()
			requests := provider.requests[before:]
			provider.mu.Unlock()
			if len(requests) > 0 {
				data, _ := json.Marshal(requests[0].Tools)
				return strings.Contains(string(data), "subtask_run")
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("模型沒有收到請求")
		return false
	}
	if offered(runtime) {
		t.Error("預設就提供子任務")
	}
	for _, enabled := range []bool{true, false, true} {
		settings, err := runtime.UpdateServiceSettings(ctx, domain.UpdateServiceSettingsInput{ServiceName: "NR", Subtasks: &enabled})
		if err != nil || settings.Subtasks != enabled {
			t.Fatalf("%+v %v", settings, err)
		}
		if got := offered(runtime); got != enabled {
			t.Errorf("設定 %v，實際 %v", enabled, got)
		}
	}
	config := runtime.Config
	config.Subtasks = false
	if err := runtime.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loadPersistedServiceSettings(&config); err != nil {
		t.Fatal(err)
	}
	restarted, err := Build(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close(ctx) })
	if !offered(restarted) {
		t.Error("重新啟動後沒有沿用設定")
	}
}
