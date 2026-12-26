package openaicompat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"AgenticService/src/domain"
)

func TestNativeChatGrammarErrorStopsSameRequestRetry(t *testing.T) {
	model, count := terminalSmokeModel(t, false, 3, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, terminalSmokeStream(`{"error":{"code":500,"message":"got exception: Unexpected empty grammar stack after accepting piece: find (1622)"}}`))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := model.Stream(ctx, domain.ModelRequest{Tools: []domain.ToolDefinition{{Name: "plan_get"}}}, nil)
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Code != "500" || pe.Retryable || count.Load() != 1 {
		t.Fatalf("嘗試次數=%d，錯誤=%v", count.Load(), err)
	}
}

func TestTextPlanningCapabilityUsesChatWireProtocol(t *testing.T) {
	for _, tc := range []struct{ claude, responses, want bool }{{false, false, true}, {true, false, false}, {false, true, false}} {
		m := &Model{useClaude: tc.claude, useResponses: tc.responses}
		if got := m.Capabilities("model").TextPlanningTools; got != tc.want {
			t.Fatalf("claude=%t responses=%t text=%t", tc.claude, tc.responses, got)
		}
	}
}
