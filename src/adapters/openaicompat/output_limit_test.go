package openaicompat

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"AgenticService/src/domain"
)

// Responses 達到輸出上限與其他協定一樣視為截斷的回覆：保留內容與用量，不交付工具，也不當成連線失敗重送。
func TestResponsesOutputLimitIsTruncation(t *testing.T) {
	incomplete := func(reason, output string) string {
		return `{"type":"response.incomplete","response":{"model":"synthetic","status":"incomplete","incomplete_details":{"reason":"` + reason + `"},"output":[` + output + `],"usage":{"input_tokens":70,"input_tokens_details":{"cached_tokens":60},"output_tokens":20,"total_tokens":90}}}`
	}
	reasoning := `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"}`
	call := `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"file_write","arguments":"{\"path\":\"a.txt\",\"content\":\"寫到一半"}`
	complete := `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"file_write","arguments":"{}"}`
	message := `{"type":"message","content":[{"type":"output_text","text":"寫到一半"}]}`
	for name, test := range map[string]struct {
		events  []string
		content string
	}{
		"只有思考":    {[]string{incomplete("max_output_tokens", reasoning)}, ""},
		"文字":      {[]string{`{"type":"response.output_text.delta","delta":"寫到"}`, incomplete("max_output_tokens", message)}, "寫到一半"},
		"工具參數":    {[]string{incomplete("max_output_tokens", reasoning+","+call)}, ""},
		"完整的工具呼叫": {[]string{incomplete("max_output_tokens", complete)}, ""},
	} {
		toolSeen := false
		result, err := decodeCodexStream(strings.NewReader(terminalSmokeStream(test.events...)), "model", "", "", func(event domain.ModelEvent) error {
			toolSeen = toolSeen || event.Type == domain.ModelEventToolCallDelta
			return nil
		})
		if err != nil || result.StopReason != "length" || result.Content != test.content || len(result.ToolCalls) != 0 || result.Continuation != nil {
			t.Errorf("%s：%+v，%v", name, result, err)
		}
		if result.Usage.OutputTokens != 20 || result.Usage.CacheReadTokens != 60 {
			t.Errorf("%s：用量 %+v", name, result.Usage)
		}
		if toolSeen != strings.Contains(name, "工具") {
			t.Errorf("%s：工具片段 = %v", name, toolSeen)
		}
	}
	for _, reason := range []string{"content_filter", ""} {
		var failure *ProviderError
		_, err := decodeCodexStream(strings.NewReader(terminalSmokeStream(incomplete(reason, message))), "model", "", "", nil)
		if !errors.As(err, &failure) || failure.Code != "response.incomplete" {
			t.Errorf("原因 %q：%v", reason, err)
		}
	}
}

func TestTemporaryStatusesAreRetried(t *testing.T) {
	for status, want := range map[int]bool{408: true, 429: true, 500: true, 502: true, 503: true, 504: true, 520: true, 521: true, 522: true, 523: true, 524: true, 529: true,
		400: false, 401: false, 404: false, 413: false, 501: false, 505: false, 525: false, 526: false} {
		failure, _ := providerHTTPError(&http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody}, "")
		if failure.TemporaryProviderFailure() != want {
			t.Errorf("狀態碼 %d 可重試 = %v", status, !want)
		}
	}
}
