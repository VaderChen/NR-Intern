package openaicompat

import (
	"AgenticService/src/domain"
	"encoding/json"
	"strings"
	"testing"
)

// 各協定以不同欄位回報快取命中量；都已包含在輸入總量內，不可重複計算。
func TestCachedTokensAreReportedSmoke(t *testing.T) {
	want := domain.Usage{InputTokens: 120, OutputTokens: 8, TotalTokens: 128, CacheReadTokens: 90}
	for name, payload := range map[string]string{
		"OpenAI 相容": `{"prompt_tokens":120,"completion_tokens":8,"total_tokens":128,"prompt_tokens_details":{"cached_tokens":90}}`,
		"最外層欄位":     `{"prompt_tokens":120,"completion_tokens":8,"total_tokens":128,"prompt_cache_hit_tokens":90}`,
	} {
		var usage usagePayload
		if err := json.Unmarshal([]byte(payload), &usage); err != nil {
			t.Fatal(err)
		}
		if got := usage.domainUsage(domain.Usage{}); got != want {
			t.Errorf("%s 用量不符：%+v", name, got)
		}
	}
	// 細項可能是 null；不能讓整個回應解析失敗。
	var empty usagePayload
	if err := json.Unmarshal([]byte(`{"prompt_tokens":120,"prompt_tokens_details":null}`), &empty); err != nil || empty.domainUsage(domain.Usage{}).CacheReadTokens != 0 {
		t.Fatalf("null 細項：%+v %v", empty, err)
	}
	var responses codexUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":120,"output_tokens":8,"total_tokens":128,"input_tokens_details":{"cached_tokens":90}}`), &responses); err != nil {
		t.Fatal(err)
	}
	if got := responses.domainUsage(); got != want {
		t.Errorf("Responses 用量不符：%+v", got)
	}
}

// 長對話的結構摘要只留尾段，且必須從完整的一項開始，索引才對得上。
func TestRecentShapeKeepsWholeItemsSmoke(t *testing.T) {
	messages := make([]chatMessage, 400)
	for index := range messages {
		messages[index].Role = "assistant"
	}
	full := DescribeChatMessages(messages)
	got := recentShape(full)
	if len(got) > maxLoggedShapeBytes+8 || !strings.HasSuffix(got, " 399:assistant") {
		t.Fatalf("摘要未限制長度或遺失尾段：%d", len(got))
	}
	for _, item := range strings.Fields(strings.TrimPrefix(got, "… ")) {
		if _, role, found := strings.Cut(item, ":"); !found || role != "assistant" {
			t.Fatalf("不完整的項目：%q", item)
		}
	}
	if short := DescribeChatMessages(messages[:3]); recentShape(short) != short {
		t.Fatal("短摘要不應改動")
	}
}
