package application

import (
	"AgenticService/src/domain"
	"math"
	"testing"
)

func TestPricedRunUsageWithoutPriceLeavesCostUnset(t *testing.T) {
	raw := &domain.RunUsage{
		ProviderID:   "provider",
		Model:        "model",
		InputTokens:  120,
		OutputTokens: 8,
		TotalTokens:  128,
	}
	got := pricedRunUsage(raw, "provider", "model", map[string]map[string]domain.ModelPrice{})
	if got == nil || got.TotalTokens != 128 {
		t.Fatalf("usage = %+v, want token snapshot", got)
	}
	if got.EstimatedCostUSD != nil || got.Currency != "" {
		t.Fatalf("usage = %+v, missing price must not produce cost", got)
	}
}

func TestSessionUsageGroupsRunsAndDoesNotDoubleCountRetryOrCancel(t *testing.T) {
	canceled := domain.Run{ID: "run-canceled", Usage: &domain.RunUsage{
		ProviderID: "provider", Model: "model", InputTokens: 100, OutputTokens: 20, TotalTokens: 120,
	}}
	retry := domain.Run{ID: "run-retry", Usage: &domain.RunUsage{
		ProviderID: "provider", Model: "model", InputTokens: 80, OutputTokens: 10, TotalTokens: 90,
	}}
	runs := []domain.Run{canceled, retry}
	first := summarizeSessionUsage(runs)
	second := summarizeSessionUsage(runs)
	if first.TotalTokens != 210 || first.InputTokens != 180 || first.OutputTokens != 30 {
		t.Fatalf("session usage = %+v, want total=210 input=180 output=30", first)
	}
	if len(first.ByModel) != 1 || first.ByModel[0].TotalTokens != 210 {
		t.Fatalf("grouped usage = %+v, want one 210-token group", first.ByModel)
	}
	if second.TotalTokens != first.TotalTokens || len(second.ByModel) != len(first.ByModel) {
		t.Fatalf("re-reading usage changed the aggregate: first=%+v second=%+v", first, second)
	}
}

func TestSaveRunUsageIsIdempotentForCanceledRun(t *testing.T) {
	run := domain.Run{ProviderID: "provider", Model: "model"}
	result := domain.RunResult{Usage: &domain.RunUsage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}}
	prices := map[string]map[string]domain.ModelPrice{
		"provider": {"model": {InputPerMillion: 1, OutputPerMillion: 2, Currency: "USD"}},
	}
	saveRunUsage(&run, &result, prices)
	saveRunUsage(&run, &result, prices)
	if run.Usage == nil || run.Usage.TotalTokens != 120 {
		t.Fatalf("run usage = %+v, want one 120-token snapshot", run.Usage)
	}
	if run.Usage.EstimatedCostUSD == nil || math.Abs(*run.Usage.EstimatedCostUSD-0.00014) > 1e-12 {
		t.Fatalf("estimated cost = %v, want 0.00014", run.Usage.EstimatedCostUSD)
	}
}

func TestSessionUsageKeepsCacheTokens(t *testing.T) {
	part := domain.RunUsage{ProviderID: "provider", Model: "model", InputTokens: 100, OutputTokens: 20, TotalTokens: 120, CacheReadTokens: 80, CacheWriteTokens: 10}
	withParts := part
	withParts.ByModel = []domain.RunUsage{part}
	got := summarizeSessionUsage([]domain.Run{{ID: "one", Usage: &withParts}, {ID: "two", Usage: &part}})
	if got.TotalTokens != 240 || got.CacheReadTokens != 160 || got.CacheWriteTokens != 20 {
		t.Fatalf("usage = %+v", got)
	}
	if len(got.ByModel) != 1 || got.ByModel[0].CacheReadTokens != 160 || got.ByModel[0].CacheWriteTokens != 20 {
		t.Fatalf("by model = %+v", got.ByModel)
	}
}

// 快取讀取通常只要一般輸入的一成以下；以單一輸入單價計算會大幅高估實際費用。
func TestPricedRunUsageAppliesCachePrices(t *testing.T) {
	rate := func(value float64) *float64 { return &value }
	usage := domain.RunUsage{InputTokens: 1_000_000, OutputTokens: 100_000, TotalTokens: 1_100_000, CacheReadTokens: 900_000, CacheWriteTokens: 60_000}
	base := domain.ModelPrice{InputPerMillion: 4, OutputPerMillion: 20}
	read, both := base, base
	read.CacheReadPerMillion = rate(0.2)
	both.CacheReadPerMillion, both.CacheWritePerMillion = rate(0.2), rate(5)
	excessive := usage
	excessive.CacheReadTokens = 2_000_000
	for name, test := range map[string]struct {
		usage domain.RunUsage
		price domain.ModelPrice
		want  float64
	}{
		"未設定時維持一般單價":  {usage, base, 6},
		"只設定讀取":       {usage, read, 0.1*4 + 0.9*0.2 + 2},
		"讀取與寫入":       {usage, both, 0.04*4 + 0.9*0.2 + 0.06*5 + 2},
		"用量不合理時不套用折扣": {excessive, both, 6},
	} {
		got := pricedRunUsage(&test.usage, "p", "m", map[string]map[string]domain.ModelPrice{"p": {"m": test.price}})
		if got.EstimatedCostUSD == nil || math.Abs(*got.EstimatedCostUSD-test.want) > 1e-9 {
			t.Errorf("%s：%v，應為 %v", name, got.EstimatedCostUSD, test.want)
		}
	}
}

// 快速模式的單價不同：沒有設定倍率時不估算，也不與一般速度混在同一筆。
func TestFastUsageIsPricedSeparately(t *testing.T) {
	run := domain.RunUsage{InputTokens: 2_000_000, OutputTokens: 200_000, TotalTokens: 2_200_000, ByModel: []domain.RunUsage{
		{ProviderID: "p", Model: "m", InputTokens: 1_000_000, OutputTokens: 100_000, TotalTokens: 1_100_000},
		{ProviderID: "p", Model: "m", InputTokens: 1_000_000, OutputTokens: 100_000, TotalTokens: 1_100_000, Fast: true},
	}}
	prices := func(multiplier float64) map[string]map[string]domain.ModelPrice {
		return map[string]map[string]domain.ModelPrice{"p": {"m": {InputPerMillion: 4, OutputPerMillion: 20, FastMultiplier: multiplier}}}
	}
	if got := pricedRunUsage(&run, "p", "m", prices(0)); got.EstimatedCostUSD != nil || got.ByModel[0].EstimatedCostUSD == nil || got.ByModel[1].EstimatedCostUSD != nil {
		t.Fatalf("沒有倍率時不應估算快速模式：%+v", got)
	}
	got := pricedRunUsage(&run, "p", "m", prices(2))
	if got.EstimatedCostUSD == nil || math.Abs(*got.EstimatedCostUSD-18) > 1e-9 {
		t.Fatalf("成本 %v，應為 18", got.EstimatedCostUSD)
	}
	session := summarizeUsageSnapshots([]domain.RunUsage{*got, *got})
	if len(session.ByModel) != 2 || session.ByModel[0].Fast || !session.ByModel[1].Fast || math.Abs(*session.ByModel[1].EstimatedCostUSD-24) > 1e-9 {
		t.Fatalf("兩種速度應分開列出：%+v", session.ByModel)
	}
}

// 網路搜尋按次計費：沒有設定單價時不估算，避免顯示偏低的成本。
func TestWebSearchesArePriced(t *testing.T) {
	run := domain.RunUsage{InputTokens: 1_000_000, OutputTokens: 100_000, TotalTokens: 1_100_000, WebSearches: 30}
	prices := func(search *float64) map[string]map[string]domain.ModelPrice {
		return map[string]map[string]domain.ModelPrice{"p": {"m": {InputPerMillion: 4, OutputPerMillion: 20, WebSearchPerThousand: search}}}
	}
	if got := pricedRunUsage(&run, "p", "m", prices(nil)); got.EstimatedCostUSD != nil {
		t.Fatalf("沒有搜尋單價時不應估算：%v", *got.EstimatedCostUSD)
	}
	price := 10.0
	got := pricedRunUsage(&run, "p", "m", prices(&price))
	if got.EstimatedCostUSD == nil || math.Abs(*got.EstimatedCostUSD-6.3) > 1e-9 {
		t.Fatalf("成本 %v，應為 6.3", got.EstimatedCostUSD)
	}
	if session := summarizeUsageSnapshots([]domain.RunUsage{*got, *got}); session.WebSearches != 60 || session.ByModel[0].WebSearches != 60 {
		t.Fatalf("累計搜尋次數不正確：%+v", session)
	}
}
