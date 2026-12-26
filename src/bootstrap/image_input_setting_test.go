package bootstrap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 舊版以嚴格模式讀取設定檔，多一個欄位就無法啟動；因此只有關閉時才寫入，而且要能讀回。
func TestImageInputSettingIsWrittenOnlyWhenDisabled(t *testing.T) {
	config := DefaultConfig()
	config.DataDir = t.TempDir()
	if !config.ImageInput {
		t.Fatal("圖片輸入應預設開啟")
	}
	for _, enabled := range []bool{true, false, true} {
		settings := serviceSettingsFromConfig(config)
		settings.ImageInput = enabled
		if err := persistServiceSettings(config.DataDir, settings); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(config.DataDir, serviceSettingsFilename))
		if err != nil {
			t.Fatal(err)
		}
		if written := strings.Contains(string(data), "image_input"); written == enabled {
			t.Errorf("開啟 = %v 時寫入欄位 = %v", enabled, written)
		}
		loaded := DefaultConfig()
		loaded.DataDir = config.DataDir
		if err := loadPersistedServiceSettings(&loaded); err != nil || loaded.ImageInput != enabled {
			t.Errorf("讀回 %v，應為 %v（%v）", loaded.ImageInput, enabled, err)
		}
	}
}
