package filestore

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// legacyRunFile 是改為逐筆寫出之前的整份格式。
type legacyRunFile struct {
	Version int                         `json:"version"`
	Runs    map[string]domain.Run       `json:"runs"`
	Usage   map[string]runUsageSnapshot `json:"usage,omitempty"`
}

func sampleRunStore(count int) (map[string]domain.Run, map[string]runUsageSnapshot) {
	runs, usage := map[string]domain.Run{}, map[string]runUsageSnapshot{}
	for index := range count {
		id, at := fmt.Sprintf("run_%03d", index), time.Unix(int64(index), 0).UTC()
		value := domain.RunUsage{Model: "m", InputTokens: index, TotalTokens: index + 1}
		runs[id] = domain.Run{
			ID: id, SessionID: "session_a", Status: domain.RunStatusCompleted, Input: "引號 \" 換行 \n <標籤> \u2028", CreatedAt: at, CompletedAt: &at, Usage: &value,
			Metadata: map[string]any{"巢狀": map[string]any{"值": []any{1.5, nil, true}}},
			Result:   &domain.RunResult{Message: domain.Message{ID: "m" + id, Content: strings.Repeat("回覆", index)}},
		}
		usage[id] = runUsageSnapshot{SessionID: "session_a", Usage: value}
	}
	return runs, usage
}

func writeWholeRunFile(target io.Writer, revision string, runs map[string]domain.Run, usage map[string]runUsageSnapshot) error {
	_, err := writeRunFile(target, revision, runs, usage, func(string) ([]byte, error) { return nil, nil })
	return err
}

func readWholeRunFile(content string, runs map[string]domain.Run, usage map[string]runUsageSnapshot) (string, error) {
	return readRunFile(strings.NewReader(content), func(id string, run domain.Run, _ runPlace) { runs[id] = run }, usage)
}

// 新舊版本必須能互相讀取對方寫出的檔案，升級或退回舊版都不會遺失歷史。
func TestRunFileIsCompatibleWithTheWholeFileFormat(t *testing.T) {
	for _, count := range []int{0, 1, 40} {
		runs, usage := sampleRunStore(count)
		var written strings.Builder
		if err := writeWholeRunFile(&written, "rev_1", runs, usage); err != nil {
			t.Fatal(err)
		}
		var legacy legacyRunFile
		if err := json.Unmarshal([]byte(written.String()), &legacy); err != nil {
			t.Fatalf("舊版無法讀取：%v", err)
		}
		if legacy.Version != runFileVersion || !reflect.DeepEqual(legacy.Runs, runs) || !reflect.DeepEqual(legacy.Usage, usage) {
			t.Errorf("%d 筆：舊版讀到的內容不同", count)
		}
		old, err := json.MarshalIndent(legacyRunFile{Version: runFileVersion, Runs: runs, Usage: usage}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{"舊格式": string(old), "新格式": written.String()} {
			gotRuns, gotUsage := map[string]domain.Run{}, map[string]runUsageSnapshot{}
			revision, err := readWholeRunFile(content, gotRuns, gotUsage)
			if err != nil {
				t.Fatalf("%s：%v", name, err)
			}
			if want := map[string]string{"新格式": "rev_1"}[name]; revision != want {
				t.Errorf("%s：識別碼為 %q，應為 %q", name, revision, want)
			}
			if !reflect.DeepEqual(gotRuns, runs) || !reflect.DeepEqual(gotUsage, usage) {
				t.Errorf("%s，%d 筆：讀回的內容不同", name, count)
			}
		}
	}
}

func TestReadRunFileMatchesUnmarshalOnUnusualContent(t *testing.T) {
	runs, usage := sampleRunStore(3)
	var complete strings.Builder
	if err := writeWholeRunFile(&complete, "rev_1", runs, usage); err != nil {
		t.Fatal(err)
	}
	contents := []string{"", "null", "{}", "[]", `"text"`, `{"runs":null,"usage":null}`, `{"runs":[]}`, `{"runs":{"a":3}}`, `{"revision":7,"runs":{}}`, `{"runs":{"a":{"id":"a"}},"future":{"x":[1,{"y":2}]},"version":9}`, complete.String() + "x", complete.String() + "{}"}
	for length := 1; length < complete.Len()-1; length += 37 {
		contents = append(contents, complete.String()[:length])
	}
	for _, content := range contents {
		var legacy legacyRunFile
		want := json.Unmarshal([]byte(content), &legacy)
		gotRuns, gotUsage := map[string]domain.Run{}, map[string]runUsageSnapshot{}
		_, got := readWholeRunFile(content, gotRuns, gotUsage)
		if (got == nil) != (want == nil) {
			t.Errorf("%.60q：錯誤為 %v，json.Unmarshal 為 %v", content, got, want)
		}
		if want == nil && (len(gotRuns) != len(legacy.Runs) || len(gotUsage) != len(legacy.Usage)) {
			t.Errorf("%.60q：內容不同", content)
		}
	}
}

// 寫入失敗時，記憶體狀態、淘汰清單與已提交的檔案都必須維持原狀。
func TestRunRepositoryRestoresStateAfterFailedWrite(t *testing.T) {
	ctx := context.Background()
	repository, err := NewRunRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repository.retention = 3
	runs, _ := sampleRunStore(5)
	for index := range 4 {
		if err := repository.Save(ctx, runs[fmt.Sprintf("run_%03d", index)]); err != nil {
			t.Fatal(err)
		}
	}
	committedPath := repository.filePath
	committed, err := os.ReadFile(committedPath)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() (map[string]domain.Run, map[string]runUsageSnapshot, []string) {
		gotRuns, gotUsage := map[string]domain.Run{}, map[string]runUsageSnapshot{}
		for id, run := range repository.runs {
			gotRuns[id] = cloneRun(run)
		}
		for id, value := range repository.usage {
			gotUsage[id] = value
		}
		return gotRuns, gotUsage, append([]string(nil), repository.pruned...)
	}
	wantRuns, wantUsage, wantPruned := snapshot()
	if len(wantPruned) != 1 {
		t.Fatalf("前置狀態應已淘汰一筆：%v", wantPruned)
	}
	existing, oldest := runs["run_002"], runs["run_004"]
	existing.Status, existing.Usage = domain.RunStatusFailed, &domain.RunUsage{TotalTokens: 99}
	oldest.ID, oldest.CreatedAt = "run_new_but_oldest", time.Unix(-1, 0)
	repository.filePath = filepath.Join(filepath.Dir(committedPath), "missing", "runs.json")
	for name, operation := range map[string]func() error{
		"更新既有項目":   func() error { return repository.Save(ctx, existing) },
		"新增並淘汰":    func() error { return repository.Save(ctx, runs["run_004"]) },
		"新增後自己被淘汰": func() error { return repository.Save(ctx, oldest) },
		"刪除整個對話":   func() error { _, err := repository.DeleteSession(ctx, "session_a"); return err },
	} {
		if operation() == nil {
			t.Fatalf("%s：預期寫入失敗", name)
		}
		gotRuns, gotUsage, gotPruned := snapshot()
		if !reflect.DeepEqual(gotRuns, wantRuns) || !reflect.DeepEqual(gotUsage, wantUsage) || !reflect.DeepEqual(gotPruned, wantPruned) {
			t.Errorf("%s：失敗後狀態未完整回復", name)
		}
	}
	if after, err := os.ReadFile(committedPath); err != nil || string(after) != string(committed) {
		t.Error("失敗改動了已提交的檔案", err)
	}
}

func BenchmarkRunRepositorySaveAtRetentionLimit(b *testing.B) {
	repository, err := NewRunRepository(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	repository.runs, repository.usage = sampleRunStore(defaultRunRetention)
	run := repository.runs["run_400"]
	b.ReportAllocs()
	for b.Loop() {
		if err := repository.Save(context.Background(), run); err != nil {
			b.Fatal(err)
		}
	}
}
