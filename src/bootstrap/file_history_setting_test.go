package bootstrap

import (
	"AgenticService/src/domain"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 舊版以嚴格模式讀取設定檔，多一個欄位就無法啟動；因此只有關閉時才寫入，而且要能讀回。
func TestFileHistorySettingIsWrittenOnlyWhenDisabled(t *testing.T) {
	config := DefaultConfig()
	config.DataDir = t.TempDir()
	if !config.FileHistory {
		t.Fatal("檔案還原應預設開啟")
	}
	for _, enabled := range []bool{true, false, true} {
		settings := serviceSettingsFromConfig(config)
		settings.FileHistory = enabled
		if err := persistServiceSettings(config.DataDir, settings); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(config.DataDir, serviceSettingsFilename))
		if err != nil {
			t.Fatal(err)
		}
		if written := strings.Contains(string(data), "file_history"); written == enabled {
			t.Errorf("開啟 = %v 時寫入欄位 = %v", enabled, written)
		}
		loaded := DefaultConfig()
		loaded.DataDir = config.DataDir
		if err := loadPersistedServiceSettings(&loaded); err != nil || loaded.FileHistory != enabled {
			t.Errorf("讀回 %v，應為 %v（%v）", loaded.FileHistory, enabled, err)
		}
	}
}

// 切換立即生效，不必重新啟動；重新啟動後沿用。
func TestFileHistorySettingAppliesImmediately(t *testing.T) {
	config := DefaultConfig()
	config.DataDir, config.RAMDisk.Enabled = t.TempDir(), false
	build := func() *Runtime {
		if err := loadPersistedServiceSettings(&config); err != nil {
			t.Fatal(err)
		}
		runtime, err := Build(config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = runtime.Close(context.Background()) })
		return runtime
	}
	saves := func(runtime *Runtime, sessionID string) bool {
		directory := filepath.Join(config.DataDir, "sessions", sessionID)
		if err := os.MkdirAll(directory, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := runtime.FileHistory.BeforeWrite(context.Background(), sessionID, "run_1", filepath.Join(directory, "a.txt"), nil); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(filepath.Join(directory, "file-history"))
		return err == nil
	}
	runtime := build()
	if !saves(runtime, "session_on") {
		t.Error("預設沒有保存")
	}
	settings, err := runtime.ServiceSettings(context.Background())
	if err != nil || !settings.FileHistory {
		t.Fatalf("%+v %v", settings, err)
	}
	disabled := false
	if settings, err = runtime.UpdateServiceSettings(context.Background(), domain.UpdateServiceSettingsInput{ServiceName: settings.ServiceName, FileHistory: &disabled}); err != nil || settings.FileHistory {
		t.Fatalf("%+v %v", settings, err)
	}
	if saves(runtime, "session_off") {
		t.Error("關閉後仍保存")
	}
	_ = runtime.Close(context.Background())
	if saves(build(), "session_restarted") {
		t.Error("重新啟動後沒有沿用設定")
	}
}
