package bootstrap

import (
	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phpdave11/gofpdf"
)

// 舊版以嚴格模式讀取設定檔，因此只有開啟時才寫入；重新啟動後沿用。
func TestPDFInputSettingIsWrittenOnlyWhenEnabled(t *testing.T) {
	ctx := context.Background()
	runtime := buildTestRuntime(t, newFakeProvider(t), false, true)
	if settings, err := runtime.ServiceSettings(ctx); err != nil || settings.PDFInput {
		t.Fatalf("PDF 直接輸入應預設關閉：%+v %v", settings, err)
	}
	for _, enabled := range []bool{true, false, true} {
		settings, err := runtime.UpdateServiceSettings(ctx, domain.UpdateServiceSettingsInput{ServiceName: "NR", PDFInput: &enabled})
		if err != nil || settings.PDFInput != enabled || !settings.ImageInput {
			t.Fatalf("%+v %v", settings, err)
		}
		if unchanged, err := runtime.UpdateServiceSettings(ctx, domain.UpdateServiceSettingsInput{ServiceName: "NR"}); err != nil || unchanged.PDFInput != enabled {
			t.Errorf("省略欄位時應保留設定：%v %v", unchanged.PDFInput, err)
		}
		data, err := os.ReadFile(filepath.Join(runtime.Config.DataDir, serviceSettingsFilename))
		if err != nil || strings.Contains(string(data), "pdf_input") != enabled {
			t.Errorf("開啟 = %v 時的設定檔：%s（%v）", enabled, data, err)
		}
		loaded := DefaultConfig()
		loaded.DataDir = runtime.Config.DataDir
		if err := loadPersistedServiceSettings(&loaded); err != nil || loaded.PDFInput != enabled {
			t.Errorf("讀回 %v，應為 %v（%v）", loaded.PDFInput, enabled, err)
		}
	}
}

// 切換後下一個 Run 就會採用，重新啟動後沿用；以模型端實際收到的內容為準。
func TestPDFInputSettingAppliesToTheNextRun(t *testing.T) {
	ctx, provider := context.Background(), newFakeProvider(t)
	declared := buildTestRuntime(t, provider, false, true)
	if err := declared.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// 沒有回報容量的模型採用保守的小視窗，放不下 PDF。
	declared.Config.Providers["fake"].OpenAICompatible.ContextWindow = 128_000
	runtime, err := Build(declared.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(ctx) })
	workspace, err := runtime.Application.CreateWorkspace(ctx, domain.CreateWorkspaceInput{Name: "測試", ProviderIDs: []string{"fake"}, DefaultProviderID: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	document := gofpdf.New("P", "mm", "A4", "")
	document.AddPage()
	var file bytes.Buffer
	if err := document.Output(&file); err != nil {
		t.Fatal(err)
	}
	attachments, err := filestore.NewAttachmentRepository(runtime.Config.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	sent := func(runtime *Runtime) bool {
		t.Helper()
		session, err := runtime.Application.CreateSession(ctx, "general-agent", domain.CreateSessionInput{Title: "測試", WorkspaceID: workspace.ID})
		if err != nil {
			t.Fatal(err)
		}
		attachment, err := attachments.Save(ctx, session.ID, "報告.pdf", "application/pdf", bytes.NewReader(file.Bytes()), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		provider.mu.Lock()
		before := len(provider.requests)
		provider.mu.Unlock()
		if _, err := runtime.Application.StartRun(ctx, domain.RunInput{SessionID: session.ID, UserInput: "請看附件", AttachmentIDs: []string{attachment.ID}}); err != nil {
			t.Fatal(err)
		}
		for range 500 {
			provider.mu.Lock()
			requests := provider.requests[before:]
			provider.mu.Unlock()
			if len(requests) > 0 {
				data, _ := json.Marshal(requests[0].Messages)
				return strings.Contains(string(data), "data:application/pdf;base64,") && strings.Contains(string(data), `"filename":"報告.pdf"`)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("模型沒有收到請求")
		return false
	}
	if sent(runtime) {
		t.Error("預設就送出 PDF")
	}
	for _, enabled := range []bool{true, false, true} {
		if _, err := runtime.UpdateServiceSettings(ctx, domain.UpdateServiceSettingsInput{ServiceName: "NR", PDFInput: &enabled}); err != nil {
			t.Fatal(err)
		}
		if got := sent(runtime); got != enabled {
			t.Errorf("設定 %v，實際 %v", enabled, got)
		}
	}
	config := runtime.Config
	config.PDFInput = false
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
	if !sent(restarted) {
		t.Error("重新啟動後沒有沿用設定")
	}
}
