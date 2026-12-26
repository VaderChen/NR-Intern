package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/tokens"
	"context"
	"testing"
	"time"
)

func TestRunBudgetTrackerAccumulatesMultiTurnUsage(t *testing.T) {
	tracker := newRunBudgetTracker(domain.RunBudget{MaxTurns: 4}, time.Now())
	tracker.addUsage(domain.Usage{InputTokens: 120, OutputTokens: 8, TotalTokens: 128})
	tracker.addUsage(domain.Usage{InputTokens: 240, OutputTokens: 12})

	usage := tracker.usageSnapshot()
	if usage.InputTokens != 360 || usage.OutputTokens != 20 || usage.Total() != 380 {
		t.Fatalf("usage = %+v, want input=360 output=20 total=380", usage)
	}
}

func TestModelUsageSeparatesFastMode(t *testing.T) {
	tracker := newRunBudgetTracker(domain.RunBudget{MaxTurns: 4}, time.Now())
	ctx := context.WithValue(context.Background(), runBudgetContextKey{}, tracker)
	model := &scriptedModel{}
	for _, fast := range []bool{false, true, true} {
		model.responses = append(model.responses, domain.ModelResponse{ProviderID: "p", Model: "m", Content: "好", Usage: domain.Usage{InputTokens: 10, TotalTokens: 10, Fast: fast}})
	}
	for range model.responses {
		if _, err := streamWithBudget(ctx, model, domain.ModelRequest{}, nil, tokens.NewHeuristicCounter()); err != nil {
			t.Fatal(err)
		}
	}
	usage := tracker.modelUsage()
	if len(usage) != 2 || usage[0].Fast || usage[0].InputTokens != 10 || !usage[1].Fast || usage[1].InputTokens != 20 {
		t.Fatalf("兩種速度應分開累計：%+v", usage)
	}
}
