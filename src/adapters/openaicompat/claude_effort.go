package openaicompat

import (
	"AgenticService/src/domain"
	"net/url"
	"strings"
)

// 思考程度屬於提示的一部分：對話中途改變請求層級的 output_config.effort，整份快取都可能失效。
// 改在切換的位置放一則只含程度的 system 訊息，請求層級維持對話開始時的值，先前的內容仍可命中。
//
// 依據：https://platform.claude.com/docs/en/build-with-claude/effort-per-message
// OpenAI Responses 的 configuration_update 用途相同（https://developers.openai.com/api/docs/guides/reasoning），
// 見 prepareCodexUpdates。只對官方端點生效：相容服務可能忽略這些內容，讓使用者的設定無聲失效。

const claudeEffortBeta = "mid-conversation-output-config-2026-07-01"

type claudeOutputConfig struct {
	Effort string `json:"effort"`
}

func isOfficialClaude(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	return err == nil && strings.EqualFold(parsed.Hostname(), "api.anthropic.com")
}

// changesThinking 判斷能否在對話中途以訊息改變思考程度；明確拒收過的模型除外。
func (m *Model) changesThinking(model string) bool {
	_, rejected := m.rejectedThinkingChanges.Load(model)
	return !rejected && (m.useClaude && m.officialClaude || m.useResponses && m.officialOpenAI)
}

// claudeEffort 將思考程度轉成 effort；空字串代表沿用模型預設。
// 共用選單的最低兩檔在 Claude 對應 low；不假設模型允許關閉思考，
// 也不將 effort 塞進 thinking.type 或 reasoning_effort。
func claudeEffort(mode string) (string, error) {
	effort, err := domain.NormalizeThinkingMode(mode)
	if effort == domain.ThinkingModeNone || effort == domain.ThinkingModeMinimal {
		effort = domain.ThinkingModeLow
	}
	return effort, err
}
