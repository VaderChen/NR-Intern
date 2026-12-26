package harness

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"testing"
)

type syntheticProviderFailure string

func (f syntheticProviderFailure) Error() string               { return "synthetic provider failure" }
func (f syntheticProviderFailure) ProviderFailureKind() string { return string(f) }

// 重新開啟對話時畫面只讀得到 operation_finished，錯誤碼必須留在這筆紀錄裡。
func TestOperationFinishedRecordsProviderFailureCode(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		want  any
	}{
		{"authentication", fmt.Errorf("model: %w", syntheticProviderFailure(domain.ProviderAuthFailed)), domain.ProviderAuthFailed},
		{"protocol", fmt.Errorf("%w: missing tool_calls", domain.ErrProviderProtocol), domain.ProviderProtocolIncompatible},
		{"unclassified provider failure", syntheticProviderFailure(""), nil},
		{"other failure", errors.New("synthetic"), nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sessions := newMemorySessions(testSession())
			runner := newTestRunner(sessions, &scriptedModel{errors: []error{test.cause}}, &fakeTools{})
			if _, err := runner.Run(context.Background(), Input{Session: testSession(), UserInput: "工作"}, nil); err == nil {
				t.Fatal("預期 Run 失敗")
			}
			entry, err := sessions.LatestEntryOfType(context.Background(), testSession().ID, domain.SessionEntryOperationFinished)
			if err != nil || entry.Data["status"] != domain.OperationStatusFailed || entry.Data["error_code"] != test.want {
				t.Fatalf("entry = %+v, err = %v, want code %v", entry.Data, err, test.want)
			}
		})
	}
}
