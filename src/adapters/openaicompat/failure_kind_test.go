package openaicompat

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProviderFailureKind(t *testing.T) {
	tests := []struct {
		name string
		err  *ProviderError
		want string
	}{
		{"nil", nil, ""},
		{"missing key uses a generic code", &ProviderError{StatusCode: 401, Code: "invalid_request_error"}, domain.ProviderAuthFailed},
		{"forbidden", &ProviderError{StatusCode: 403}, domain.ProviderAuthFailed},
		{"local credential", &ProviderError{Operation: "authorization"}, domain.ProviderAuthFailed},
		{"local Codex credential", &ProviderError{Operation: "Codex model catalog authorization"}, domain.ProviderAuthFailed},
		{"stream authentication", &ProviderError{Code: "authentication_error"}, domain.ProviderAuthFailed},
		{"usage limit", &ProviderError{StatusCode: 429, Code: "usage_limit_reached"}, domain.ProviderLimitReached},
		{"quota behind forbidden", &ProviderError{StatusCode: 403, Code: "insufficient_quota"}, domain.ProviderLimitReached},
		{"stream rate limit", &ProviderError{Code: "rate_limit_error", Retryable: true}, domain.ProviderLimitReached},
		{"unsupported parameter", &ProviderError{StatusCode: 400, Code: "unsupported_parameter"}, domain.ProviderRequestRejected},
		{"unknown model", &ProviderError{StatusCode: 404}, domain.ProviderRequestRejected},
		{"numeric stream code", &ProviderError{Code: "400"}, domain.ProviderRequestRejected},
		{"overloaded", &ProviderError{StatusCode: 529}, domain.ProviderUnavailable},
		{"stream overloaded", &ProviderError{Code: "overloaded_error", Retryable: true}, domain.ProviderUnavailable},
		{"connection", &ProviderError{Operation: "connection", Retryable: true}, domain.ProviderUnavailable},
		{"incomplete output", &ProviderError{Code: "response.incomplete", Retryable: true}, ""},
		{"unknown stream failure", &ProviderError{Operation: "stream", Code: "generation_failed"}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.err.ProviderFailureKind(); got != test.want {
				t.Fatalf("ProviderFailureKind() = %q, want %q", got, test.want)
			}
		})
	}
}

// 分類必須能從模型實際回傳的錯誤鏈取得，而不只是單獨建立的錯誤值。
func TestModelErrorsCarryFailureKind(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(writer, `{"error":{"message":"You didn't provide an API key.","type":"invalid_request_error","code":null}}`)
	}))
	defer server.Close()
	model, err := New(Config{BaseURL: server.URL, Model: "synthetic", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = model.Stream(context.Background(), domain.ModelRequest{History: []domain.Message{{Role: "user", Content: "hi"}}}, nil)
	var failure domain.ProviderFailure
	if !errors.As(err, &failure) || failure.ProviderFailureKind() != domain.ProviderAuthFailed || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("err = %v", err)
	}
}
