package filestore

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func eventStore(t *testing.T, count int) (*RunEventRepository, string) {
	t.Helper()
	repository, err := NewRunEventRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for sequence := 1; sequence <= count; sequence++ {
		event := domain.Event{
			SchemaVersion: "1.0", ID: fmt.Sprint("evt_", sequence), Type: "message.delta", SessionID: "session_a", RunID: "run_a", Sequence: int64(sequence),
			CreatedAt: time.Unix(int64(sequence), 0).UTC(), Payload: map[string]any{"delta": strings.Repeat("片段", sequence%5*2000)},
		}
		if err := repository.Append(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	path, err := repository.eventPath("run_a")
	if err != nil {
		t.Fatal(err)
	}
	return repository, path
}

// 不論索引是否存在、每頁多大，逐頁讀取的內容都必須與一次讀完相同。
func TestEventPagesMatchFullList(t *testing.T) {
	ctx := context.Background()
	repository, path := eventStore(t, 23)
	want, err := repository.List(ctx, "run_a", 0)
	if err != nil || len(want) != 23 {
		t.Fatalf("前置資料：%d，%v", len(want), err)
	}
	for _, limit := range []int{0, 1, 7, 22, 23, 24, 100} {
		for _, indexed := range []bool{true, false} {
			var got []domain.Event
			for after, more := int64(0), true; more; {
				if !indexed {
					repository.indexes.delete("run_a")
				}
				var page []domain.Event
				if page, more, err = repository.ListPage(ctx, "run_a", after, limit); err != nil {
					t.Fatal(err)
				}
				if len(page) == 0 || len(page) > max(limit, 1) {
					t.Fatalf("limit %d：這一頁有 %d 筆", limit, len(page))
				}
				got, after = append(got, page...), page[len(page)-1].Sequence
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("limit %d、索引 %v：內容不同", limit, indexed)
			}
		}
	}
	for _, after := range []int64{23, 40} {
		if page, more, err := repository.ListPage(ctx, "run_a", after, 5); len(page) != 0 || more || err != nil {
			t.Errorf("已讀到末尾仍回報 %d 筆、more=%v、%v", len(page), more, err)
		}
	}
	if last, found, err := repository.Last(ctx, "run_a"); err != nil || !found || !reflect.DeepEqual(last, want[22]) {
		t.Errorf("末筆不同：%v %v %v", last.ID, found, err)
	}
	// 尾端不完整或不屬於這個 Run 時不可採信，必須交回完整驗證與修復。
	complete, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"沒有換行":     strings.TrimSuffix(string(complete), "\n"),
		"寫到一半":     string(complete) + `{"schema_version":"1.0","id":"evt_`,
		"尾端為 NUL":  string(complete) + "\x00\x00\x00",
		"空檔案":      "",
		"其他 Run 的": strings.ReplaceAll(string(complete), `"run_a"`, `"run_b"`),
		"末行損壞":     string(complete) + "{}\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, found, err := repository.Last(ctx, "run_a"); found || err != nil {
			t.Errorf("%s：found=%v，%v", name, found, err)
		}
	}
	if _, found, err := repository.Last(ctx, "run_missing"); found || err != nil {
		t.Errorf("不存在的檔案：found=%v，%v", found, err)
	}
}
