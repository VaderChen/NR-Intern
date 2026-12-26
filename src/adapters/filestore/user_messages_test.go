package filestore

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// 由索引直接找出的使用者訊息，必須與完整讀取後篩選的結果相同，包含撤回、重新開啟與外觀相似的內容。
func TestVisitUserMessagesMatchesFullScan(t *testing.T) {
	ctx := context.Background()
	for seed := range uint64(5) {
		random := rand.New(rand.NewPCG(seed, 7))
		directory := t.TempDir()
		repository, err := NewSessionRepository(directory)
		if err != nil {
			t.Fatal(err)
		}
		session, err := repository.Create(ctx, "agent", domain.CreateSessionInput{Title: "t"})
		if err != nil {
			t.Fatal(err)
		}
		check := func(step int) {
			t.Helper()
			all, err := repository.ListMessages(ctx, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, message := range slices.Backward(all) {
				if message.Role == "user" {
					want = append(want, message.ID)
				}
			}
			for _, limit := range []int{1, 3, 1000} {
				var got []string
				if err := repository.VisitUserMessages(ctx, session.ID, func(message domain.Message) bool {
					got = append(got, message.ID)
					return len(got) < limit
				}); err != nil {
					t.Fatal(err)
				}
				if expected := want[:min(limit, len(want))]; !slices.Equal(got, expected) {
					t.Fatalf("種子 %d 第 %d 步，最多 %d 則：%v，應為 %v", seed, step, limit, got, expected)
				}
			}
		}
		check(-1)
		var ids []string
		for step := range 40 {
			entry := domain.SessionEntry{Type: domain.SessionEntryMessage}
			id := fmt.Sprintf("msg_%d", step)
			switch pick := random.IntN(10); {
			case pick < 3:
				entry.Message = &domain.Message{ID: id, Role: "user", Content: "提問 " + id}
			case pick < 7:
				// 內容與中繼資料都出現相同字樣，仍不是使用者訊息。
				entry.Message = &domain.Message{ID: id, Role: "tool", Content: strings.Repeat(`{"role":"user"}`, 5), Metadata: map[string]any{"inner": map[string]any{"role": "user"}}}
			case pick < 9 || len(ids) == 0:
				entry.Type, entry.Data = domain.SessionEntryTurnStarted, map[string]any{"role": "user"}
			default:
				entry.Type, entry.Data = domain.SessionEntryMessagesRetracted, map[string]any{"from_message_id": ids[random.IntN(len(ids))]}
			}
			if entry.Message != nil {
				ids = append(ids, id)
			}
			if _, err := repository.AppendEntry(ctx, session.ID, entry); err != nil {
				t.Fatal(err)
			}
			if step%9 == 8 {
				// 重新開啟後索引由檔案重建。
				if repository, err = NewSessionRepository(directory); err != nil {
					t.Fatal(err)
				}
			}
			check(step)
		}
	}
	repository, err := NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.VisitUserMessages(ctx, "ses_missing", func(domain.Message) bool { return true }); err == nil {
		t.Fatal("不存在的對話應回報錯誤")
	}
}
