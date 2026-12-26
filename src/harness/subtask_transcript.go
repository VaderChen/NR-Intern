package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"sync"
	"time"
)

// subtaskTranscript 是子任務的對話紀錄，只在記憶體中，隨子任務結束釋放。子任務只讀取資料，中斷後重做即可，
// 不需要為了復原而逐筆落盤。只供 Harness 內部使用，不支援對話本身的增刪改。
type subtaskTranscript struct {
	mu      sync.Mutex
	entries []domain.SessionEntry
}

var (
	_ ports.SessionRepository         = (*subtaskTranscript)(nil)
	_ ports.SessionEntryBatchAppender = (*subtaskTranscript)(nil)
)

var errSubtaskTranscript = fmt.Errorf("%w: 子任務的對話紀錄不支援這項操作", domain.ErrInvalidInput)

func (t *subtaskTranscript) Create(context.Context, string, domain.CreateSessionInput) (domain.Session, error) {
	return domain.Session{}, errSubtaskTranscript
}

func (t *subtaskTranscript) List(context.Context, string) ([]domain.Session, error) {
	return nil, errSubtaskTranscript
}

func (t *subtaskTranscript) Get(context.Context, string) (domain.Session, error) {
	return domain.Session{}, errSubtaskTranscript
}

func (t *subtaskTranscript) Update(context.Context, domain.Session) error {
	return errSubtaskTranscript
}

func (t *subtaskTranscript) Delete(context.Context, string) error { return errSubtaskTranscript }

func (t *subtaskTranscript) AppendEntry(ctx context.Context, sessionID string, entry domain.SessionEntry) (domain.SessionEntry, error) {
	saved, err := t.AppendEntries(ctx, sessionID, []domain.SessionEntry{entry})
	if err != nil {
		return domain.SessionEntry{}, err
	}
	return saved[0], nil
}

func (t *subtaskTranscript) AppendEntries(ctx context.Context, sessionID string, entries []domain.SessionEntry) ([]domain.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	start := len(t.entries)
	for _, entry := range entries {
		entry.SessionID, entry.Sequence = sessionID, int64(len(t.entries)+1)
		if entry.ID == "" {
			entry.ID = domain.NewID("entry")
		}
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = time.Now().UTC()
		}
		t.entries = append(t.entries, entry)
	}
	return append([]domain.SessionEntry(nil), t.entries[start:]...), nil
}

func (t *subtaskTranscript) ListEntries(ctx context.Context, sessionID string) ([]domain.SessionEntry, error) {
	entries, _, err := t.ListEntriesPage(ctx, sessionID, 0, 0)
	return entries, err
}

func (t *subtaskTranscript) ListEntriesAfter(ctx context.Context, sessionID string, afterSequence int64) ([]domain.SessionEntry, error) {
	entries, _, err := t.ListEntriesPage(ctx, sessionID, afterSequence, 0)
	omitted := ports.OmittedContent(ctx)
	for index, entry := range entries {
		if _, found := omitted[entry.Sequence]; found && entry.Message != nil {
			message := *entry.Message
			message.Content, entries[index].Message = "", &message
		}
	}
	return entries, err
}

func (t *subtaskTranscript) ListEntriesPage(_ context.Context, _ string, afterSequence int64, limit int) ([]domain.SessionEntry, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// 序號從 1 開始連續編號，與位置一一對應。
	entries := t.entries[min(max(0, int(afterSequence)), len(t.entries)):]
	hasMore := limit > 0 && len(entries) > limit
	if hasMore {
		entries = entries[:limit]
	}
	return append([]domain.SessionEntry(nil), entries...), hasMore, nil
}

func (t *subtaskTranscript) LatestEntryOfType(_ context.Context, _, entryType string) (domain.SessionEntry, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for index := len(t.entries) - 1; index >= 0; index-- {
		if t.entries[index].Type == entryType {
			return t.entries[index], nil
		}
	}
	return domain.SessionEntry{}, fmt.Errorf("%w: %s entry", domain.ErrNotFound, entryType)
}

func (t *subtaskTranscript) ListMessages(context.Context, string) ([]domain.Message, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	messages := []domain.Message{}
	for _, entry := range t.entries {
		if entry.Type == domain.SessionEntryMessage && entry.Message != nil {
			messages = append(messages, *entry.Message)
		}
	}
	return messages, nil
}

func (t *subtaskTranscript) ListRecentMessages(ctx context.Context, sessionID string, limit int) ([]domain.Message, error) {
	messages, err := t.ListMessages(ctx, sessionID)
	if limit > 0 && len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	return messages, err
}
