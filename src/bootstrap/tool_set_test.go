package bootstrap

import (
	"AgenticService/src/tools"
	nativeshell "AgenticService/src/tools/native/shell"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 精簡工具集是預設值：工具目錄每一輪都會整份進入提示，小型與本機模型在十幾個工具
// 之間挑選既慢又容易挑錯。需要完整能力時才由管理介面打開。
func TestEffectiveAllowedToolsUsesLeanSetByDefault(t *testing.T) {
	config := Config{AllowedTools: []string{
		"plan_get", "plan_create", "plan_step_update", "plan_loop_interrupt", "directory_list", "directory_create",
		"file_read", "file_search", "file_compare", "file_write", "file_edit",
		"document_inspect", "document_read", "document_create", "document_convert",
		"document_edit", "http_fetch", "shell_exec", "shell_job", "ssh_exec",
		"memory_search", "memory_remember", "memory_forget", "ask_user", "tool_result_read",
	}}

	lean := EffectiveAllowedTools(config)

	if len(lean) != len(LeanToolNames) {
		t.Fatalf("lean set = %v, want %v", lean, LeanToolNames)
	}
	// 文件產出留在精簡集合裡：使用者說「給我 Excel」時，沒有這些工具就只能用
	// shell 寫一個沒有 BOM 的 CSV 交差。局部編輯、SSH 與記憶仍然要擴充工具集。
	if !strings.Contains(strings.Join(lean, ","), "document_create") {
		t.Fatalf("document_create must stay in the lean set: %v", lean)
	}
	// 問答選單同理：中途需要使用者決定是基本互動。放進擴充集合等於預設關掉它，
	// 模型就只能自己猜，或把選擇題寫進最終答案要使用者再開一輪。
	if !strings.Contains(strings.Join(lean, ","), "ask_user") {
		t.Fatalf("ask_user must stay in the lean set: %v", lean)
	}
	// LOOP 的煞車。發佈過一版是關著的：LOOP 跑得起來，Agent 卻沒有工具可以
	// 中止，而「可以隨時打斷」是這個功能的前提之一。
	if !strings.Contains(strings.Join(lean, ","), "plan_loop_interrupt") {
		t.Fatalf("plan_loop_interrupt must stay in the lean set: %v", lean)
	}
	// 截短註記直接要求模型使用續讀工具；少了它，註記就是一條做不到的指示。
	if !strings.Contains(strings.Join(lean, ","), "tool_result_read") {
		t.Fatalf("tool_result_read must stay in the lean set: %v", lean)
	}
	if !strings.Contains(strings.Join(lean, ","), "file_write") {
		t.Fatal("lean tools must include raw source writing")
	}
	for _, name := range []string{"file_edit", "ssh_exec", "document_edit", "memory_remember", "http_fetch"} {
		if strings.Contains(strings.Join(lean, ","), name) {
			t.Fatalf("%q must not be in the lean set: %v", name, lean)
		}
	}

	config.ExtendedTools = true
	full := EffectiveAllowedTools(config)
	if len(full) != len(config.AllowedTools) {
		t.Fatalf("extended set = %d tools, want the full allowlist (%d)", len(full), len(config.AllowedTools))
	}
}

// allowlist 明確排除的工具，不會因為精簡集合而被放回來。
func TestLeanSetNeverWidensTheConfiguredAllowlist(t *testing.T) {
	config := Config{AllowedTools: []string{"file_read", "plan_get"}}

	lean := EffectiveAllowedTools(config)

	if strings.Join(lean, ",") != "file_read,plan_get" {
		t.Fatalf("lean set = %v, want only the configured tools", lean)
	}
}

// allowlist 為空原本代表不設限；精簡模式下改為只公開精簡集合。
func TestLeanSetAppliesWhenAllowlistIsEmpty(t *testing.T) {
	lean := EffectiveAllowedTools(Config{})
	if len(lean) != len(LeanToolNames) {
		t.Fatalf("lean set = %v, want the lean tool names", lean)
	}
}

// 工具檢索預設開啟，而且升級上來的安裝必須維持開啟：舊的 service-settings.json
// 沒有這個欄位，若被當成 false，大型 MCP 目錄就會悄悄回到整份進提示的行為。
func TestToolRetrievalDefaultsToOnAndSurvivesLegacySettings(t *testing.T) {
	if !DefaultConfig().ToolRetrieval {
		t.Fatal("MCP tool retrieval must default to on")
	}

	directory := t.TempDir()
	legacy := `{"service_name":"nr-intern","extended_tools":true}`
	if err := os.WriteFile(filepath.Join(directory, serviceSettingsFilename), []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy settings: %v", err)
	}
	config := DefaultConfig()
	config.DataDir = directory
	if err := loadPersistedServiceSettings(&config); err != nil {
		t.Fatalf("loadPersistedServiceSettings: %v", err)
	}
	if !config.ToolRetrieval {
		t.Fatal("legacy settings turned MCP tool retrieval off")
	}
	if !config.ExtendedTools {
		t.Fatal("legacy settings were not applied at all")
	}

	// 管理介面明確關閉後，重新載入必須維持關閉。
	settings := serviceSettingsFromConfig(config)
	settings.ToolRetrieval = false
	if err := persistServiceSettings(directory, settings); err != nil {
		t.Fatalf("persistServiceSettings: %v", err)
	}
	reloaded := DefaultConfig()
	reloaded.DataDir = directory
	if err := loadPersistedServiceSettings(&reloaded); err != nil {
		t.Fatalf("loadPersistedServiceSettings: %v", err)
	}
	if reloaded.ToolRetrieval {
		t.Fatal("an explicit off was not persisted")
	}
}

// 使用者自訂 allowlist 幾乎不會列到計畫工具，但少了它們 Agent 就無法回報進度、
// 也無法中止 LOOP。這幾個一律保底補上。
func TestEnsurePlanningToolsKeepsTheLoopBrake(t *testing.T) {
	augmented := ensurePlanningTools([]string{"file_read"})
	for _, required := range []string{"plan_get", "plan_create", "plan_step_update", "plan_loop_interrupt", "tool_result_read"} {
		if !strings.Contains(strings.Join(augmented, ","), required) {
			t.Fatalf("%q 應被保底補上：%v", required, augmented)
		}
	}
	// 空的 allowlist 代表「不設限」，這時不該憑空生出一份清單把其他工具關掉。
	if result := ensurePlanningTools(nil); result != nil {
		t.Fatalf("空 allowlist 應維持不設限，得到 %v", result)
	}
}

// 背景命令只能由 shell_exec 啟動；舊設定沒有列出 shell_job 時一併提供，不允許 Shell 的設定則不提供。
func TestShellJobFollowsShellPermission(t *testing.T) {
	if values := ensurePlanningTools([]string{"shell_exec"}); !containsString(values, "shell_job") {
		t.Errorf("shell_exec 可用時應能查看背景命令：%v", values)
	}
	if values := ensurePlanningTools([]string{"file_read"}); containsString(values, "shell_job") {
		t.Errorf("沒有 shell_exec 時不應提供：%v", values)
	}
	if !nativeshell.NewJobTool().Definition().RequiresPermission {
		t.Error("沒有 Shell 權限的對話不應看到")
	}
	names := approvalToolNames([]tools.NativeTool{nativeshell.New(0, 0), nativeshell.NewJobTool()})
	if strings.Join(names, ",") != "shell_exec,mcp__*" {
		t.Errorf("只有啟動命令需要核准：%v", names)
	}
}
