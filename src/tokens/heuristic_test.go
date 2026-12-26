package tokens

import (
	"AgenticService/src/domain"
	"strings"
	"testing"
)

// TestEstimateTextChineseIsNotQuarteredLikeASCII 是這個套件存在的理由：
// 舊的 characters/4 估算對中文低估 3～4 倍，使 context 預算完全失效。
func TestEstimateTextChineseIsNotQuarteredLikeASCII(t *testing.T) {
	counter := NewHeuristicCounter()
	chinese := strings.Repeat("繁體中文字", 200) // 1000 個 CJK 字元

	estimate := counter.EstimateText(chinese)

	if estimate < 900 {
		t.Fatalf("estimate = %d, want at least 900 tokens for 1000 CJK runes", estimate)
	}
	legacy := len([]rune(chinese)) / 4
	if estimate <= legacy*2 {
		t.Fatalf("estimate = %d is not meaningfully above the characters/4 assumption (%d)", estimate, legacy)
	}
}

func TestEstimateTextASCIIUsesFourCharactersPerToken(t *testing.T) {
	counter := NewHeuristicCounter()
	text := strings.Repeat("a", 400)

	if got, want := counter.EstimateText(text), 100; got != want {
		t.Fatalf("estimate = %d, want %d", got, want)
	}
}

func TestEstimateTextMixedContent(t *testing.T) {
	counter := NewHeuristicCounter()

	chinese := counter.EstimateText(strings.Repeat("字", 100))
	ascii := counter.EstimateText(strings.Repeat("a", 100))

	if chinese <= ascii {
		t.Fatalf("CJK estimate %d must exceed the ASCII estimate %d for the same rune count", chinese, ascii)
	}
}

func TestEstimateTextCountsFullWidthPunctuation(t *testing.T) {
	counter := NewHeuristicCounter()

	if got := counter.EstimateText("，。：；"); got < 4 {
		t.Fatalf("estimate = %d, want full-width punctuation counted like CJK", got)
	}
}

func TestEstimateMessagesIncludesToolCallArguments(t *testing.T) {
	counter := NewHeuristicCounter()
	bare := []domain.Message{{Role: "assistant"}}
	withCall := []domain.Message{{Role: "assistant", ToolCalls: []domain.ToolCall{{
		ID:        "call_1",
		Name:      "shell_exec",
		Arguments: map[string]any{"command": strings.Repeat("echo hello ", 20)},
	}}}}

	if counter.EstimateMessages(withCall) <= counter.EstimateMessages(bare) {
		t.Fatal("tool call arguments must contribute to the estimate")
	}
}

func TestEstimateToolsCountsSchemas(t *testing.T) {
	counter := NewHeuristicCounter()
	definitions := []domain.ToolDefinition{{
		Name:        "file_search",
		Description: "在 workspace 內搜尋檔案內容",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"pattern": map[string]any{"type": "string"}}},
	}}

	if counter.EstimateTools(definitions) <= 0 {
		t.Fatal("tool definitions must contribute to the estimate")
	}
	if counter.EstimateTools(nil) != 0 {
		t.Fatal("no definitions must cost nothing")
	}
}

func TestZeroValueCounterFallsBackToDefaults(t *testing.T) {
	var counter HeuristicCounter

	if got, want := counter.EstimateText(strings.Repeat("a", 400)), 100; got != want {
		t.Fatalf("estimate = %d, want %d", got, want)
	}
}

func TestEstimateToolsReusesOnlyIdenticalContracts(t *testing.T) {
	counter := NewHeuristicCounter()
	definition := func(contract, text string) domain.ToolDefinition {
		return domain.ToolDefinition{Name: "tool", Description: "說明", ContractID: contract, InputSchema: map[string]any{"type": "object", "description": text}}
	}
	short, long := definition("", "短"), definition("", strings.Repeat("很長的說明", 100))
	wantShort, wantLong := counter.EstimateTools([]domain.ToolDefinition{short}), counter.EstimateTools([]domain.ToolDefinition{long})
	if wantLong <= wantShort+400 {
		t.Fatalf("估算不合理：%d %d", wantShort, wantLong)
	}
	short.ContractID, long.ContractID = "contract-short", "contract-long"
	for range 2 {
		if got := counter.EstimateTools([]domain.ToolDefinition{short, long}); got != counter.EstimateTools([]domain.ToolDefinition{definition("", "短"), definition("", strings.Repeat("很長的說明", 100))}) {
			t.Fatalf("沿用後的估算不同：%d", got)
		}
	}
	// 權重不同的計數器不能共用結果。
	heavy := &HeuristicCounter{CJKTokensPerRune: 2, ASCIITokensPerRune: 0.25, OtherTokensPerRune: 0.5, MessageOverhead: 4, ToolCallOverhead: 10, ToolDefinitionOverhead: 8}
	if got := heavy.EstimateTools([]domain.ToolDefinition{long}); got < wantLong+400 {
		t.Fatalf("不同權重沿用了舊結果：%d", got)
	}
}
