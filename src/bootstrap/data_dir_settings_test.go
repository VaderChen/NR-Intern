package bootstrap

import (
	"AgenticService/src/mcpclient"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// -data-dir 指定的目錄同時決定從哪裡讀取主控台儲存的設定，否則重新啟動後設定會消失。
func TestLoadConfigReadsSettingsFromOverriddenDataDir(t *testing.T) {
	configured, override := t.TempDir(), t.TempDir()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"data_dir":"`+filepath.ToSlash(configured)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for directory, id := range map[string]string{configured: "configured", override: "override"} {
		if err := persistMCPSettings(directory, map[string]mcpclient.ServerConfig{id: {ID: id, Transport: "streamable-http", URL: "http://127.0.0.1:1/mcp"}}); err != nil {
			t.Fatal(err)
		}
	}
	for dataDir, want := range map[string]string{"": "configured", override: "override"} {
		config, err := LoadConfigForData(path, dataDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := config.MCPServers[want]; !ok || len(config.MCPServers) != 1 {
			t.Fatalf("資料目錄 %q 讀到 %v", dataDir, config.MCPServers)
		}
		if dataDir != "" && !strings.HasSuffix(filepath.ToSlash(config.DataDir), filepath.ToSlash(dataDir)) {
			t.Fatalf("資料目錄 = %q", config.DataDir)
		}
	}
}
