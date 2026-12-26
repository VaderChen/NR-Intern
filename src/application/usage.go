package application

import (
	"AgenticService/src/domain"
	"sort"
	"strings"
)

// UpdateModelPrices 替換後續用量計算的價格快照，不回寫歷史 Run 的成本。
func (s *Service) UpdateModelPrices(values map[string]map[string]domain.ModelPrice) {
	prices := cloneModelPrices(values)
	s.mu.Lock()
	s.modelPrices = prices
	s.mu.Unlock()
}

func (s *Service) saveRunUsage(run *domain.Run, result *domain.RunResult) {
	s.mu.Lock()
	prices := s.modelPrices
	s.mu.Unlock()
	saveRunUsage(run, result, prices)
}

// cloneModelPrices 複製設定值，讓 Service 不會持有可被呼叫端改寫的 map。
func cloneModelPrices(values map[string]map[string]domain.ModelPrice) map[string]map[string]domain.ModelPrice {
	if len(values) == 0 {
		return map[string]map[string]domain.ModelPrice{}
	}
	result := make(map[string]map[string]domain.ModelPrice, len(values))
	for providerID, models := range values {
		providerID = strings.TrimSpace(providerID)
		if providerID == "" {
			continue
		}
		result[providerID] = make(map[string]domain.ModelPrice, len(models))
		for model, price := range models {
			model = strings.TrimSpace(model)
			if model != "" {
				result[providerID][model] = price
			}
		}
	}
	return result
}

// pricedRunUsage 只接受後端設定的 USD 價格，並清除引擎可能夾帶的成本，
// 避免非信任的 Agent 實作自行捏造金額出現在歷史 Run。
func pricedRunUsage(raw *domain.RunUsage, providerID, model string, prices map[string]map[string]domain.ModelPrice) *domain.RunUsage {
	if raw == nil {
		return nil
	}
	usage := *raw
	usage.ProviderID = strings.TrimSpace(providerID)
	usage.Model = strings.TrimSpace(model)
	if usage.TotalTokens <= 0 {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	usage.EstimatedCostUSD = nil
	usage.Currency = ""
	if len(raw.ByModel) > 0 {
		usage.ByModel = nil
		var input, output, total int
		cost := 0.0
		known := true
		for _, part := range raw.ByModel {
			part.ByModel = nil
			priced := pricedRunUsage(&part, part.ProviderID, part.Model, prices)
			usage.ByModel = append(usage.ByModel, *priced)
			input += priced.InputTokens
			output += priced.OutputTokens
			total += priced.TotalTokens
			if priced.EstimatedCostUSD == nil {
				known = false
			} else {
				cost += *priced.EstimatedCostUSD
			}
		}
		if input != usage.InputTokens || output != usage.OutputTokens || total != usage.TotalTokens {
			usage.ByModel = nil
			return &usage
		}
		if known {
			usage.EstimatedCostUSD = &cost
			usage.Currency = "USD"
		}
		return &usage
	}
	if usage.InputTokens == 0 && usage.OutputTokens == 0 {
		return &usage
	}
	price, ok := prices[usage.ProviderID][usage.Model]
	if !ok || (strings.TrimSpace(price.Currency) != "" && !strings.EqualFold(strings.TrimSpace(price.Currency), "USD")) {
		return &usage
	}
	cost := (inputCost(usage, price) + float64(usage.OutputTokens)*price.OutputPerMillion) / 1_000_000
	if usage.Fast {
		if price.FastMultiplier <= 0 {
			return &usage
		}
		cost *= price.FastMultiplier
	}
	if usage.WebSearches > 0 {
		if price.WebSearchPerThousand == nil {
			return &usage
		}
		cost += float64(usage.WebSearches) * *price.WebSearchPerThousand / 1000
	}
	usage.EstimatedCostUSD = &cost
	usage.Currency = "USD"
	return &usage
}

// inputCost 將快取讀取與寫入改用各自的單價；兩者都已包含在 InputTokens 內。
func inputCost(usage domain.RunUsage, price domain.ModelPrice) float64 {
	cost := float64(usage.InputTokens) * price.InputPerMillion
	// 回報的快取用量超過輸入總量時不可信，維持一般單價，避免算出負值。
	if usage.CacheReadTokens < 0 || usage.CacheWriteTokens < 0 || usage.CacheReadTokens+usage.CacheWriteTokens > usage.InputTokens {
		return cost
	}
	if price.CacheReadPerMillion != nil {
		cost += float64(usage.CacheReadTokens) * (*price.CacheReadPerMillion - price.InputPerMillion)
	}
	if price.CacheWritePerMillion != nil {
		cost += float64(usage.CacheWriteTokens) * (*price.CacheWritePerMillion - price.InputPerMillion)
	}
	return cost
}

func saveRunUsage(run *domain.Run, result *domain.RunResult, prices map[string]map[string]domain.ModelPrice) {
	if run == nil || result == nil || result.Usage == nil {
		return
	}
	usage := pricedRunUsage(result.Usage, run.ProviderID, run.Model, prices)
	run.Usage = usage
	result.Usage = usage
}

type sessionUsageGroup struct {
	usage     domain.RunUsage
	costKnown bool
}

// summarizeSessionUsage 只讀取已保存的 Run 快照，不掃描 transcript 或事件，
// 因此重新載入 Session、重試同一請求都不會把同一輪 token 再算一次。
func summarizeSessionUsage(runs []domain.Run) *domain.SessionUsage {
	values := make([]domain.RunUsage, 0, len(runs))
	for _, run := range runs {
		if run.Usage != nil {
			values = append(values, *run.Usage)
		}
	}
	return summarizeUsageSnapshots(values)
}

func summarizeUsageSnapshots(values []domain.RunUsage) *domain.SessionUsage {
	// 明細已包含於 Run 總數，只攤平一次，避免重複累計。
	flattened := make([]domain.RunUsage, 0, len(values))
	for _, value := range values {
		if len(value.ByModel) > 0 {
			flattened = append(flattened, value.ByModel...)
		} else {
			flattened = append(flattened, value)
		}
	}
	values = flattened
	result := &domain.SessionUsage{}
	groups := map[string]*sessionUsageGroup{}
	allCostKnown := true
	hasUsage := false
	totalCost := float64(0)
	for _, usage := range values {
		if usage.TotalTokens <= 0 {
			usage.TotalTokens = usage.InputTokens + usage.OutputTokens
		}
		result.InputTokens += usage.InputTokens
		result.OutputTokens += usage.OutputTokens
		result.TotalTokens += usage.TotalTokens
		result.CacheReadTokens += usage.CacheReadTokens
		result.CacheWriteTokens += usage.CacheWriteTokens
		result.WebSearches += usage.WebSearches
		if usage.TotalTokens <= 0 {
			continue
		}
		hasUsage = true
		key := usage.ProviderID + "\x00" + usage.Model
		if usage.Fast {
			key += "\x00fast"
		}
		group := groups[key]
		if group == nil {
			group = &sessionUsageGroup{usage: domain.RunUsage{
				ProviderID: usage.ProviderID,
				Model:      usage.Model,
				Fast:       usage.Fast,
			}, costKnown: true}
			groups[key] = group
		}
		group.usage.InputTokens += usage.InputTokens
		group.usage.OutputTokens += usage.OutputTokens
		group.usage.TotalTokens += usage.TotalTokens
		group.usage.CacheReadTokens += usage.CacheReadTokens
		group.usage.CacheWriteTokens += usage.CacheWriteTokens
		group.usage.WebSearches += usage.WebSearches
		if usage.EstimatedCostUSD == nil {
			group.costKnown = false
			allCostKnown = false
		} else {
			if group.usage.EstimatedCostUSD == nil {
				cost := float64(0)
				group.usage.EstimatedCostUSD = &cost
			}
			*group.usage.EstimatedCostUSD += *usage.EstimatedCostUSD
			totalCost += *usage.EstimatedCostUSD
		}
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result.ByModel = make([]domain.RunUsage, 0, len(keys))
	for _, key := range keys {
		group := groups[key]
		if !group.costKnown {
			group.usage.EstimatedCostUSD = nil
			group.usage.Currency = ""
		} else if group.usage.EstimatedCostUSD != nil {
			group.usage.Currency = "USD"
		}
		result.ByModel = append(result.ByModel, group.usage)
	}
	if hasUsage && allCostKnown {
		result.EstimatedCostUSD = &totalCost
		result.Currency = "USD"
	}
	return result
}
