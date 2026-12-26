package tools

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
)

// NativeTool 是 Agent 原生工具的最小擴充介面。工具實作不依賴 Harness、HTTP 或模型協定。
type NativeTool interface {
	Definition() domain.ToolDefinition
	Execute(context.Context, Invocation, ports.ToolUpdateSink) (domain.ToolExecution, error)
}

// VariableDefinition 由定義會在執行中改變的工具實作，見 RegistryConfig.ReuseDefinitions。
type VariableDefinition interface {
	DefinitionVersion() string
}

// ToggleableTool 讓工具可以在執行期被後端設定關閉。未實作這個介面的工具一律視為
// 可用；實作後，關閉狀態下工具不會出現在模型的工具清單，執行請求也會直接拒絕。
type ToggleableTool interface {
	Enabled() bool
	DisabledReason() string
}

type Invocation struct {
	Session        domain.Session
	Call           domain.ToolCall
	WorkspaceRoot  string
	WorkspaceRoots []string
	// BeforeWrite 由寫入工具在替換檔案之前呼叫，保存原本的內容供使用者還原；nil 代表不保存。
	BeforeWrite func(path string, next []byte)
}

// SandboxRoots 回傳本次工具呼叫可使用的全部根目錄；WorkspaceRoot 保留作為單目錄相容與預設工作目錄。
func (i Invocation) SandboxRoots() []string {
	if len(i.WorkspaceRoots) > 0 {
		return append([]string(nil), i.WorkspaceRoots...)
	}
	if root := strings.TrimSpace(i.WorkspaceRoot); root != "" {
		return []string{root}
	}
	return nil
}

type RegistryConfig struct {
	AllowedNames  []string
	AllowElevated bool
	// Permissions 決定哪些 permission profile 屬於 elevated。
	// 這份策略由後端設定提供，與建立 Session 時套用的是同一份，
	// 避免呼叫端自行宣告的 profile 成為提權依據。
	Permissions domain.PermissionPolicy
	// FileHistory 保存寫入工具改動前的檔案內容；可以是 nil。
	FileHistory ports.FileHistory
	// ReuseDefinitions 沿用第一次取得的定義與契約識別碼，不必每一步重建全部 schema。
	// 啟用時，定義會在執行中改變的工具必須實作 VariableDefinition，版本不同才重新取得；
	// 未啟用時每次都讀取目前的定義。
	ReuseDefinitions bool
	Logger           *slog.Logger
}

// Registry 同時是工具目錄與 ports.ToolRuntime 實作。
type Registry struct {
	mu            sync.RWMutex
	items         map[string]NativeTool
	reuse         bool
	defined       sync.Map // 工具名稱 → registeredDefinition，只在 reuse 時使用
	allowed       map[string]struct{}
	permissions   domain.PermissionPolicy
	allowElevated bool
	fileHistory   ports.FileHistory
	logger        *slog.Logger
}

func NewRegistry(config RegistryConfig, values ...NativeTool) (*Registry, error) {
	registry := &Registry{
		items:         map[string]NativeTool{},
		allowed:       stringSet(config.AllowedNames),
		permissions:   config.Permissions.Normalize(),
		allowElevated: config.AllowElevated,
		reuse:         config.ReuseDefinitions,
		fileHistory:   config.FileHistory,
		logger:        logging.Or(config.Logger),
	}
	for _, value := range values {
		if err := registry.Register(value); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

func (r *Registry) Register(value NativeTool) error {
	if value == nil {
		return fmt.Errorf("%w: native tool is nil", domain.ErrInvalidInput)
	}
	definition := value.Definition()
	name := strings.TrimSpace(definition.Name)
	if name == "" {
		return fmt.Errorf("%w: native tool name is required", domain.ErrInvalidInput)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.items[name]; exists {
		return fmt.Errorf("%w: native tool %q already registered", domain.ErrConflict, name)
	}
	r.items[name] = value
	return nil
}

type registeredDefinition struct {
	version    string
	definition domain.ToolDefinition
}

// definition 回傳含契約識別碼的定義；內容與其他呼叫共用，交給外部前必須先 cloneDefinition。
func (r *Registry) definition(name string, value NativeTool) domain.ToolDefinition {
	version := ""
	if r.reuse {
		if variable, ok := value.(VariableDefinition); ok {
			version = variable.DefinitionVersion()
		}
		if cached, ok := r.defined.Load(name); ok && cached.(registeredDefinition).version == version {
			return cached.(registeredDefinition).definition
		}
	}
	definition := value.Definition()
	definition.ContractID = domain.ToolContractFingerprint(definition, "native")
	if r.reuse {
		r.defined.Store(name, registeredDefinition{version: version, definition: definition})
	}
	return definition
}

func (r *Registry) Definitions(_ context.Context, session domain.Session) ([]domain.ToolDefinition, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	definitions := make([]domain.ToolDefinition, 0, len(r.items))
	for name, value := range r.items {
		if !r.isAllowed(name) {
			continue
		}
		if _, disabled := toolDisabledReason(value); disabled {
			continue
		}
		definition := r.definition(name, value)
		if definition.RequiresPermission && !r.elevatedAllowed(session.PermissionProfile) {
			continue
		}
		definitions = append(definitions, cloneDefinition(definition))
	}
	sort.Slice(definitions, func(i, j int) bool { return definitions[i].Name < definitions[j].Name })
	return definitions, nil
}

func (r *Registry) Execute(ctx context.Context, session domain.Session, call domain.ToolCall, sink ports.ToolUpdateSink) (domain.ToolExecution, error) {
	if err := ctx.Err(); err != nil {
		return failedExecution(call, "工具未派送：操作已取消或逾時。"), err
	}
	name := strings.TrimSpace(call.Name)
	if name == "" {
		return failedExecution(call, "native tool name is required"), nil
	}
	r.mu.RLock()
	value := r.items[name]
	allowed := r.isAllowed(name)
	r.mu.RUnlock()
	if value == nil || !allowed {
		r.logger.Warn("native tool refused", "tool_name", name, "session_id", session.ID, "reason", "not_registered_or_disallowed")
		return failedExecution(call, "native tool is unavailable or disabled"), nil
	}
	if reason, disabled := toolDisabledReason(value); disabled {
		r.logger.Warn("disabled tool refused", "tool_name", name, "session_id", session.ID, "reason", reason)
		return failedExecution(call, reason), nil
	}
	definition := r.definition(name, value)
	if call.ExpectedContractID != "" && call.ExpectedContractID != definition.ContractID {
		result := failedExecution(call, "工具契約已變更，未派送；請重新讀取目錄並取得核准。")
		result.Details = map[string]any{"execution_state": domain.ToolNotDispatched, "contract_changed": true}
		return result, nil
	}
	if definition.RequiresPermission && !r.elevatedAllowed(session.PermissionProfile) {
		// 提權被擋下屬於安全事件，必須留下紀錄。
		r.logger.Warn("elevated tool refused",
			"tool_name", name,
			"session_id", session.ID,
			"permission_profile", session.PermissionProfile,
			"allow_elevated_tools", r.allowElevated,
		)
		return failedExecution(call, "native tool requires an elevated session permission profile"), nil
	}
	workspaceRoots := SessionRoots(session)
	if len(workspaceRoots) == 0 {
		return failedExecution(call, "session workspace is unavailable"), nil
	}
	if err := ctx.Err(); err != nil {
		return failedExecution(call, "工具未派送：操作已取消或逾時。"), err
	}
	result, err := value.Execute(ctx, Invocation{
		Session:        session,
		Call:           normalizeCallArguments(cloneCall(call), definition),
		WorkspaceRoot:  workspaceRoots[0],
		WorkspaceRoots: workspaceRoots,
		BeforeWrite:    r.beforeWrite(ctx, session.ID, name),
	}, sink)
	result.ToolCallID = call.ID
	result.ToolName = name
	return result, err
}

// beforeWrite 只在 Run 之內保存。保存失敗時照常寫入：還原是額外的保障，不應讓工作無法進行。
func (r *Registry) beforeWrite(ctx context.Context, sessionID, toolName string) func(string, []byte) {
	runID := ports.RunResourcesFrom(ctx).RunID()
	if r.fileHistory == nil || runID == "" {
		return nil
	}
	return func(path string, next []byte) {
		if err := r.fileHistory.BeforeWrite(ctx, sessionID, runID, path, next); err != nil {
			r.logger.Warn("previous file content was not saved", "tool_name", toolName, "session_id", sessionID, "run_id", runID, "error", err)
		}
	}
}

func (r *Registry) ResolveDefinition(_ context.Context, session domain.Session, name string) (domain.ToolDefinition, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	registeredName := strings.TrimSpace(name)
	value := r.items[registeredName]
	if value != nil && r.isAllowed(registeredName) {
		if _, disabled := toolDisabledReason(value); !disabled {
			definition := r.definition(registeredName, value)
			if definition.Name == name && (!definition.RequiresPermission || r.elevatedAllowed(session.PermissionProfile)) {
				return cloneDefinition(definition), nil
			}
		}
	}
	return domain.ToolDefinition{}, fmt.Errorf("%w: 工具已停用或權限不足", domain.ErrNotFound)
}

func (r *Registry) ListToolNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.items))
	for name := range r.items {
		if r.isAllowed(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (r *Registry) Catalog(session *domain.Session) []domain.ToolCatalogEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	values := make([]domain.ToolCatalogEntry, 0, len(r.items))
	for name, tool := range r.items {
		definition := cloneDefinition(r.definition(name, tool))
		definition.ContractID = ""
		entry := domain.ToolCatalogEntry{
			Definition: definition,
			Allowed:    r.isAllowed(name),
			Available:  r.isAllowed(name),
		}
		if reason, disabled := toolDisabledReason(tool); disabled && entry.Allowed {
			entry.Available = false
			entry.UnavailableReason = reason
		} else if !entry.Allowed {
			entry.UnavailableReason = "tool is disabled by the backend allowlist"
		} else if definition.RequiresPermission {
			switch {
			case !r.allowElevated:
				entry.Available = false
				entry.UnavailableReason = "backend elevated tools are disabled"
			case session == nil:
				entry.Available = false
				entry.UnavailableReason = "a session is required to evaluate permission"
			case !r.elevatedAllowed(session.PermissionProfile):
				entry.Available = false
				entry.UnavailableReason = "session permission profile is not elevated"
			}
		}
		values = append(values, entry)
	}
	sort.Slice(values, func(i, j int) bool { return values[i].Definition.Name < values[j].Definition.Name })
	return values
}

func toolDisabledReason(value NativeTool) (string, bool) {
	toggleable, ok := value.(ToggleableTool)
	if !ok || toggleable.Enabled() {
		return "", false
	}
	reason := strings.TrimSpace(toggleable.DisabledReason())
	if reason == "" {
		reason = "tool is turned off in the backend settings"
	}
	return reason, true
}

// SetAllowedNames 讓管理介面在不重啟後端的情況下調整工具集。
// 空集合代表不設限制（維持既有語意）。
func (r *Registry) SetAllowedNames(names []string) {
	allowed := stringSet(names)
	r.mu.Lock()
	r.allowed = allowed
	r.mu.Unlock()
}

func (r *Registry) isAllowed(name string) bool {
	if len(r.allowed) == 0 {
		return true
	}
	_, ok := r.allowed[name]
	return ok
}

// elevatedAllowed 在沒有設定任何 elevated profile 時 fail closed：
// 未宣告就代表後端沒有授權任何 profile 使用高權限工具。
func (r *Registry) elevatedAllowed(profile string) bool {
	if !r.allowElevated {
		return false
	}
	return r.permissions.IsElevated(profile)
}

// SessionRoots 回傳這個對話的工作資料夾，第一個是預設工作目錄。
func SessionRoots(session domain.Session) []string {
	if session.Metadata == nil {
		return nil
	}
	values := []string{}
	switch roots := session.Metadata["sandbox_roots"].(type) {
	case []string:
		values = append(values, roots...)
	case []any:
		for _, value := range roots {
			if root, ok := value.(string); ok {
				values = append(values, root)
			}
		}
	}
	result := make([]string, 0, len(values)+1)
	seen := map[string]struct{}{}
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			if _, exists := seen[value]; !exists {
				seen[value] = struct{}{}
				result = append(result, value)
			}
		}
	}
	if len(result) == 0 {
		if value, _ := session.Metadata["workspace_root"].(string); strings.TrimSpace(value) != "" {
			result = append(result, strings.TrimSpace(value))
		}
	}
	return result
}

func cloneCall(call domain.ToolCall) domain.ToolCall {
	result := call
	if call.Arguments != nil {
		result.Arguments = make(map[string]any, len(call.Arguments))
		for key, value := range call.Arguments {
			result.Arguments[key] = value
		}
	}
	return result
}

func cloneDefinition(value domain.ToolDefinition) domain.ToolDefinition {
	result := value
	result.Platforms = append([]string(nil), value.Platforms...)
	result.Capabilities = append([]string(nil), value.Capabilities...)
	if value.InputSchema != nil {
		result.InputSchema = make(map[string]any, len(value.InputSchema))
		for key, item := range value.InputSchema {
			result.InputSchema[key] = item
		}
	}
	if value.OutputSchema != nil {
		result.OutputSchema = make(map[string]any, len(value.OutputSchema))
		for key, item := range value.OutputSchema {
			result.OutputSchema[key] = item
		}
	}
	return result
}

func failedExecution(call domain.ToolCall, message string) domain.ToolExecution {
	return domain.ToolExecution{
		ToolCallID: call.ID,
		ToolName:   call.Name,
		Content:    message,
		IsError:    true,
		Details:    map[string]any{"execution_state": domain.ToolNotDispatched},
	}
}

func stringSet(values []string) map[string]struct{} {
	result := map[string]struct{}{}
	for _, value := range values {
		if value = strings.ToLower(strings.TrimSpace(value)); value != "" {
			result[value] = struct{}{}
		}
	}
	return result
}
