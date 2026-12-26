package filestore

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"os"
	"testing"
)

// 批次附加只落盤一次，序號、索引與重新開啟後的內容必須和逐筆附加相同。
func TestAppendEntriesSyncsOnceSmoke(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	repository, err := NewSessionRepository(directory)
	if err != nil {
		t.Fatal(err)
	}
	session, err := repository.Create(ctx, "agent", domain.CreateSessionInput{Title: "批次"})
	if err != nil {
		t.Fatal(err)
	}
	synced := 0
	repository.syncFile = func(file *os.File) error { synced++; return file.Sync() }
	record := func(kind string) domain.SessionEntry {
		return domain.SessionEntry{Type: kind, Data: map[string]any{"kind": kind}}
	}
	if _, err := repository.AppendEntry(ctx, session.ID, record("first")); err != nil {
		t.Fatal(err)
	}
	saved, err := repository.AppendEntries(ctx, session.ID, []domain.SessionEntry{record("a"), record("b"), record("c")})
	if err != nil || synced != 2 {
		t.Fatalf("批次應只落盤一次：%d %v", synced, err)
	}
	for i, entry := range saved {
		if entry.Sequence != int64(i+2) || entry.ID == "" || entry.SessionID != session.ID {
			t.Fatalf("第 %d 筆的身分或序號錯誤：%+v", i, entry)
		}
	}
	reopened, err := NewSessionRepository(directory)
	if err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]*SessionRepository{"沿用索引": repository, "重建索引": reopened} {
		entries, more, err := store.ListEntriesPage(ctx, session.ID, 2, 1)
		if err != nil || !more || len(entries) != 1 || entries[0].Type != "b" {
			t.Fatalf("%s：分頁位置錯誤：%+v %v %v", name, entries, more, err)
		}
		latest, err := store.LatestEntryOfType(ctx, session.ID, "c")
		if err != nil || latest.Sequence != 4 {
			t.Fatalf("%s：最後一筆錯誤：%+v %v", name, latest, err)
		}
	}

	// 任一筆無法編碼時整批都不能寫入，呼叫端才能改為逐筆附加。
	broken := domain.SessionEntry{Type: "broken", Data: map[string]any{"value": func() {}}}
	if _, err := repository.AppendEntries(ctx, session.ID, []domain.SessionEntry{record("d"), broken}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("應回報無效輸入：%v", err)
	}
	if entries, err := repository.ListEntries(ctx, session.ID); err != nil || len(entries) != 4 {
		t.Fatalf("失敗的批次留下了內容：%d %v", len(entries), err)
	}

	repository.syncFile = func(*os.File) error { return errors.New("synthetic sync failure") }
	if _, err := repository.AppendEntries(ctx, session.ID, []domain.SessionEntry{record("e"), record("f")}); err == nil || errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("落盤失敗必須回報，且不能被當成未寫入：%v", err)
	}
}
