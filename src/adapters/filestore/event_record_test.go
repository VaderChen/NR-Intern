package filestore

import (
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func recordEvent(sequence int64, eventType, text string) domain.Event {
	return domain.Event{SchemaVersion: domain.EventSchemaVersion, ID: fmt.Sprintf("evt_%d", sequence), Type: eventType, RunID: "run_record", Sequence: sequence, CreatedAt: time.Unix(1, 0).UTC(),
		Payload: map[string]any{"text": text, "message": domain.Message{Role: "assistant", Content: "<b>&\n" + text}}}
}

// 原樣轉送的事件必須與解碼後的事件一致，不論來自記憶體、索引或重新掃描。
func TestEventRecordsMatchDecodedEvents(t *testing.T) {
	ctx := context.Background()
	repository, err := NewRunEventRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if records, more, err := repository.ListRecords(ctx, "run_record", 0, 10); err != nil || more || len(records) != 0 {
		t.Fatalf("沒有事件時應為空：%v %v %v", records, more, err)
	}
	const total = 90
	types := []string{"turn.start", "message.delta", "message.end", "agent.progress"}
	compare := func(label string, last int64) {
		t.Helper()
		for _, after := range []int64{0, 1, max(last-40, 0), max(last-2, 0), last - 1, last} {
			for _, limit := range []int{1, 7, 256} {
				events, eventsMore, err := repository.ListPage(ctx, "run_record", after, limit)
				if err != nil {
					t.Fatal(label, err)
				}
				records, more, err := repository.ListRecords(ctx, "run_record", after, limit)
				if err != nil || more != eventsMore || len(records) != len(events) {
					t.Fatalf("%s after=%d limit=%d：%d/%d 筆 more=%v/%v %v", label, after, limit, len(records), len(events), more, eventsMore, err)
				}
				for index, record := range records {
					var decoded domain.Event
					if err := json.Unmarshal(record.Data, &decoded); err != nil {
						t.Fatal(label, err)
					}
					if record.Sequence != events[index].Sequence || record.Type != events[index].Type || !reflect.DeepEqual(decoded, events[index]) || bytes.ContainsAny(record.Data, "\r\n") {
						t.Fatalf("%s：第 %d 筆不同\n%s", label, record.Sequence, record.Data)
					}
				}
			}
		}
	}
	for sequence := int64(1); sequence <= total; sequence++ {
		text := strings.Repeat("片段", int(sequence%5)*400)
		if sequence%30 == 0 {
			text = strings.Repeat("大", maxRecentEventBytes) // 超過保留上限的事件一律讀檔
		}
		if err := repository.Append(ctx, recordEvent(sequence, types[sequence%4], text)); err != nil {
			t.Fatal(err)
		}
		if sequence%13 == 0 || sequence%30 == 0 {
			compare(fmt.Sprintf("執行中 %d", sequence), sequence)
		}
		index, _ := repository.indexes.get("run_record")
		size := 0
		for _, line := range index.recent {
			size += len(line)
		}
		if size != index.recentBytes || size > maxRecentEventBytes || len(index.recent) > maxRecentEvents {
			t.Fatalf("保留的事件超過上限：%d 筆 %d bytes（記錄 %d）", len(index.recent), size, index.recentBytes)
		}
	}
	if err := repository.Append(ctx, recordEvent(total+1, "run.completed", "")); err != nil {
		t.Fatal(err)
	}
	if index, _ := repository.indexes.get("run_record"); len(index.recent) != 0 || index.recentBytes != 0 {
		t.Fatal("Run 結束後仍保留事件內容")
	}
	compare("結束後", total+1)
	repository.indexes.delete("run_record")
	compare("重建索引", total+1)
}

// 檔案仍開啟時改以檔案本身判斷；被刪除、取代或改寫後，不能繼續使用舊索引或回傳記憶體裡的內容。
func TestHeldEventFileDetectsExternalChanges(t *testing.T) {
	ctx := context.Background()
	for _, change := range []struct {
		name  string
		apply func(path string) error
		want  int
	}{
		{"刪除", os.Remove, 0},
		{"更名取代", func(path string) error {
			if err := os.WriteFile(path+".new", nil, 0o600); err != nil {
				return err
			}
			return os.Rename(path+".new", path)
		}, 0},
		{"就地截短", func(path string) error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.Truncate(path, int64(bytes.IndexByte(data, '\n')+1))
		}, 1},
	} {
		t.Run(change.name, func(t *testing.T) {
			repository, err := NewRunEventRepository(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for sequence := int64(1); sequence <= 3; sequence++ {
				if err := repository.Append(ctx, recordEvent(sequence, "message.delta", "片段")); err != nil {
					t.Fatal(err)
				}
			}
			if repository.streams["run_record"] == nil {
				t.Fatal("測試前提不成立：片段之間應沿用同一個檔案")
			}
			path, err := repository.eventPath("run_record")
			if err != nil {
				t.Fatal(err)
			}
			if err := change.apply(path); err != nil {
				t.Skip("此平台不允許改動開啟中的檔案：", err)
			}
			records, _, err := repository.ListRecords(ctx, "run_record", 0, 10)
			if err != nil || len(records) != change.want {
				t.Fatalf("讀到 %d 筆，預期 %d：%v", len(records), change.want, err)
			}
			if err := repository.Append(ctx, recordEvent(4, "message.delta", "片段")); err == nil {
				t.Fatal("檔案內容已改變，不能接著舊序號寫入")
			}
			if err := repository.Append(ctx, recordEvent(int64(change.want)+1, "message.delta", "片段")); err != nil {
				t.Fatal(err)
			}
			if events, err := repository.List(ctx, "run_record", 0); err != nil || len(events) != change.want+1 {
				t.Fatalf("重新寫入後讀到 %d 筆：%v", len(events), err)
			}
		})
	}
}
