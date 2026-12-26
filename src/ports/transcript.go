package ports

import (
	"AgenticService/src/domain"
	"context"
)

// MessageReader 讀取一段對話的訊息；已撤回的訊息由實作排除。
type MessageReader interface {
	ListMessages(context.Context, string) ([]domain.Message, error)
	ListRecentMessages(context.Context, string, int) ([]domain.Message, error)
}

type transcriptKey struct{}

// WithTranscript 指定工具要讀取的對話紀錄。子任務的紀錄只在記憶體中，不在 SessionRepository 裡。
func WithTranscript(ctx context.Context, reader MessageReader) context.Context {
	return context.WithValue(ctx, transcriptKey{}, reader)
}

// TranscriptFrom 回傳指定的對話紀錄；沒有指定時為 nil。
func TranscriptFrom(ctx context.Context) MessageReader {
	reader, _ := ctx.Value(transcriptKey{}).(MessageReader)
	return reader
}

// TranscriptVisitor 是 SessionRepository 與 AgentEngine 的選用能力：依序走訪對話，只在記憶體保留目前這一段。
// visit 執行期間不持有鎖，可以寫入網路；回傳的錯誤會中止走訪並原樣傳回。
type TranscriptVisitor interface {
	// VisitMessages 走訪與 ListMessages 相同的訊息。containing 非空時，
	// 實作可以略過一定不含這段文字（不分大小寫）的訊息；呼叫端仍須自行比對。
	VisitMessages(ctx context.Context, sessionID, containing string, visit func(domain.Message) error) error
	// VisitEntries 走訪與 ListEntries 相同的紀錄。
	VisitEntries(ctx context.Context, sessionID string, visit func(domain.SessionEntry) error) error
}

// TranscriptLister 是沒有逐筆走訪能力時的替代來源。
type TranscriptLister interface {
	ListMessages(context.Context, string) ([]domain.Message, error)
	ListEntries(context.Context, string) ([]domain.SessionEntry, error)
}

// VisitMessages 優先逐筆走訪；source 沒有這項能力時先取得整份清單。
func VisitMessages(ctx context.Context, source TranscriptLister, sessionID, containing string, visit func(domain.Message) error) error {
	if visitor, ok := source.(TranscriptVisitor); ok {
		return visitor.VisitMessages(ctx, sessionID, containing, visit)
	}
	messages, err := source.ListMessages(ctx, sessionID)
	if err != nil {
		return err
	}
	return visitAll(messages, visit)
}

// VisitEntries 優先逐筆走訪；source 沒有這項能力時先取得整份清單。
func VisitEntries(ctx context.Context, source TranscriptLister, sessionID string, visit func(domain.SessionEntry) error) error {
	if visitor, ok := source.(TranscriptVisitor); ok {
		return visitor.VisitEntries(ctx, sessionID, visit)
	}
	entries, err := source.ListEntries(ctx, sessionID)
	if err != nil {
		return err
	}
	return visitAll(entries, visit)
}

func visitAll[T any](values []T, visit func(T) error) error {
	for _, value := range values {
		if err := visit(value); err != nil {
			return err
		}
	}
	return nil
}
