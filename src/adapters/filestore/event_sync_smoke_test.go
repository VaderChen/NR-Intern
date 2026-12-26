package filestore

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

func appendSyncEvent(repository *RunEventRepository, sequence int64, eventType string) error {
	return repository.Append(context.Background(), domain.Event{ID: fmt.Sprintf("evt_%d", sequence), Type: eventType, RunID: "run_sync", Sequence: sequence, Payload: map[string]any{"delta": "片段"}})
}

// 串流片段與開頭標記不逐筆落盤；其他事件仍須等待落盤才算成功，並一併帶上先前的片段。
func TestEventAppendSyncsOnlyDurableEventsSmoke(t *testing.T) {
	repository, err := NewRunEventRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	synced := 0
	repository.syncFile = func(file *os.File) error { synced++; return file.Sync() }
	for index, step := range []struct {
		eventType string
		want      int
	}{
		{"run.started", 1}, {"tools.retrieved", 1}, {"agent.progress", 1}, {"turn.start", 1}, {"message.start", 1}, {"message.delta", 1}, {"message.thinking_delta", 1}, {"tool_call.delta", 1},
		{"turn.usage", 1}, {"message.end", 2}, {"tool.execution.start", 2}, {"tool.execution.update", 2}, {"tool.execution.end", 2}, {"turn.end", 2}, {"run.completed", 3},
	} {
		if err := appendSyncEvent(repository, int64(index+1), step.eventType); err != nil {
			t.Fatal(err)
		}
		if synced != step.want {
			t.Fatalf("%s 之後落盤 %d 次，預期 %d", step.eventType, synced, step.want)
		}
	}
	values, err := repository.List(context.Background(), "run_sync", 0)
	if err != nil || len(values) != 15 {
		t.Fatalf("事件不完整：%d %v", len(values), err)
	}

	// 訊息在對話紀錄已有一份，不另外等待；思考內容只存在事件裡，帶有思考的模型回覆仍須落盤。
	before := synced
	for index, message := range []domain.Message{{Role: "user"}, {Role: "tool"}, {Role: "assistant", Content: "回覆"}, {Role: "assistant", Reasoning: "思考"}} {
		event := domain.Event{ID: fmt.Sprintf("evt_message_%d", index), Type: "message.end", RunID: "run_sync", Sequence: int64(16 + index), Payload: map[string]any{"message": message}}
		if err := repository.Append(context.Background(), event); err != nil {
			t.Fatal(err)
		}
		if want := before + index/3; synced != want {
			t.Fatalf("%s 訊息之後落盤 %d 次，預期 %d", message.Role, synced, want)
		}
	}

	// 落盤失敗的事件不能回報成功。
	repository.syncFile = func(*os.File) error { return errors.New("synthetic sync failure") }
	if err := appendSyncEvent(repository, 20, "run.failed"); err == nil {
		t.Fatal("落盤失敗必須回報")
	}
}

// 串流片段之間沿用同一個檔案；需要落盤的事件、刪除與外部替換都必須結束沿用。
func TestEventAppendReusesFileOnlyWhileStreamingSmoke(t *testing.T) {
	repository, err := NewRunEventRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path, err := repository.eventPath("run_sync")
	if err != nil {
		t.Fatal(err)
	}
	add := func(sequence int64, eventType string) {
		t.Helper()
		if err := appendSyncEvent(repository, sequence, eventType); err != nil {
			t.Fatal(err)
		}
	}
	add(1, "run.started")
	if len(repository.streams) != 0 {
		t.Fatal("已落盤的事件不應保留檔案")
	}
	add(2, "message.delta")
	reused := repository.streams["run_sync"]
	add(3, "message.delta")
	if reused == nil || repository.streams["run_sync"] != reused {
		t.Fatal("連續片段應沿用同一個檔案")
	}
	add(4, "message.end")
	if len(repository.streams) != 0 {
		t.Fatal("訊息結束後應關閉檔案")
	}

	// 還原備份等操作會以新檔取代原路徑；之後的片段必須寫進新檔。
	add(5, "message.delta")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", content, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	add(6, "message.delta")
	if values, err := repository.List(context.Background(), "run_sync", 0); err != nil || len(values) != 6 {
		t.Fatalf("替換後的檔案缺少事件：%d %v", len(values), err)
	}

	if err := repository.Delete("run_sync"); err != nil {
		t.Fatal(err)
	}
	if len(repository.streams) != 0 {
		t.Fatal("刪除後不應保留檔案")
	}
	if values, err := repository.List(context.Background(), "run_sync", 0); err != nil || len(values) != 0 {
		t.Fatalf("刪除後仍有事件：%d %v", len(values), err)
	}
}

// 斷電可能讓未落盤的片段只剩檔案長度。尾段須先備份再截掉，之後仍可繼續記錄。
func TestEventLogRecoversUnwrittenTailSmoke(t *testing.T) {
	repository, err := NewRunEventRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for index, eventType := range []string{"run.started", "message.delta"} {
		if err := appendSyncEvent(repository, int64(index+1), eventType); err != nil {
			t.Fatal(err)
		}
	}
	path, err := repository.eventPath("run_sync")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(make([]byte, 512)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	values, err := repository.List(context.Background(), "run_sync", 0)
	if err != nil || len(values) != 2 {
		t.Fatalf("尾段未修復：%d %v", len(values), err)
	}
	if err := appendSyncEvent(repository, 3, "run.failed"); err != nil {
		t.Fatal(err)
	}
	// NUL 後面還有完整事件時屬於中段損壞，不能當成尾段截掉。
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(make([]byte, 16), data...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.List(context.Background(), "run_sync", 0); err == nil {
		t.Fatal("中段損壞必須隔離")
	}
}

func BenchmarkEventAppendFragment(b *testing.B) {
	repository, err := NewRunEventRepository(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	sequence := int64(0)
	for b.Loop() {
		sequence++
		if err := appendSyncEvent(repository, sequence, "message.delta"); err != nil {
			b.Fatal(err)
		}
	}
}
