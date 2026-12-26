package openaicompat

import (
	"AgenticService/src/domain"
	"net/http"
	"slices"
	"strings"
)

// defersToolLoading 判斷模型是否採用延後載入；明確拒收過的模型除外。
func (m *Model) defersToolLoading(model string) bool {
	_, rejected := m.rejectedDeferredTools.Load(model)
	return m.deferToolLoading && !rejected
}

// rejectDeferredTools 在較舊的模型或相容代理拒收延後載入時記住模型。
func (m *Model) rejectDeferredTools(err *ProviderError, model string, tools []domain.ToolDefinition) bool {
	if err.StatusCode != http.StatusBadRequest || !slices.ContainsFunc(tools, func(tool domain.ToolDefinition) bool { return tool.Deferred }) {
		return false
	}
	message := strings.ToLower(err.Message)
	if !strings.Contains(message, "defer_loading") && !strings.Contains(message, "tool_reference") {
		return false
	}
	m.rejectedDeferredTools.Store(model, true)
	m.logger.Warn("provider rejected deferred tool loading; listing the tools directly", "model", model)
	return true
}
