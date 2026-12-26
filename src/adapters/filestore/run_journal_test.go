package filestore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"AgenticService/src/domain"
)

func openRuns(t *testing.T, dir string) *RunRepository {
	t.Helper()
	repository, err := NewRunRepository(dir)
	if err != nil {
		t.Fatal(err)
	}
	return repository
}

func finishedRun(id, session string, at int) domain.Run {
	created := time.Unix(int64(at), 0).UTC()
	return domain.Run{ID: id, SessionID: session, Status: domain.RunStatusCompleted, Input: "提問 " + id, CreatedAt: created, CompletedAt: &created}
}

func saveRuns(t *testing.T, repository *RunRepository, runs ...domain.Run) {
	t.Helper()
	for _, run := range runs {
		if err := repository.Save(context.Background(), run); err != nil {
			t.Fatal(err)
		}
	}
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// listedRuns 以 ID 為鍵回傳完整內容。
func listedRuns(t *testing.T, repository *RunRepository) map[string]domain.Run {
	t.Helper()
	values, err := repository.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	runs := map[string]domain.Run{}
	for _, run := range values {
		runs[run.ID] = run
	}
	return runs
}

// 任意順序的儲存、淘汰、刪除、整理與重新開啟之後，內容都必須與最後一次儲存的一致。
func TestRunJournalReproducesTheState(t *testing.T) {
	for seed := range uint64(3) {
		random, dir := rand.New(rand.NewPCG(seed, 7)), t.TempDir()
		repository := openRuns(t, dir)
		repository.retention = 12
		volatile := domain.NewEphemeralSessionID("project_abc123")
		saved := map[string]domain.Run{}
		for step := range 300 {
			switch choice := random.IntN(100); {
			case choice < 80:
				id := random.IntN(40)
				session := fmt.Sprintf("session_%d", id%4)
				if id%9 == 8 {
					session = volatile
				}
				run := finishedRun(fmt.Sprintf("run_%02d", id), session, random.IntN(1000))
				run.Status = []domain.RunStatus{domain.RunStatusCompleted, domain.RunStatusFailed, domain.RunStatusCanceled}[random.IntN(3)]
				if random.IntN(2) == 0 {
					run.Usage = &domain.RunUsage{InputTokens: step, TotalTokens: step + 1}
				}
				if run.Input += strings.Repeat("長", random.IntN(20)*random.IntN(60)); random.IntN(4) > 0 {
					run.Result = &domain.RunResult{Message: domain.Message{ID: "m", Role: "assistant", Content: fmt.Sprintf("第 %d 步 \" \n %s", step, strings.Repeat("答", random.IntN(3000)))}}
				}
				protected := random.IntN(3) == 0
				if protected {
					repository.ProtectRun(run.ID)
				}
				saveRuns(t, repository, run)
				if protected && random.IntN(2) == 0 {
					repository.ReleaseRun(run.ID)
				}
				saved[run.ID] = run
			case choice < 88:
				if _, err := repository.DeleteSession(context.Background(), fmt.Sprintf("session_%d", random.IntN(4))); err != nil {
					t.Fatal(err)
				}
			default:
				if choice > 95 {
					if err := repository.Compact(); err != nil {
						t.Fatal(err)
					}
				}
				wantRuns, wantUsage := listedRuns(t, repository), maps.Clone(repository.usage)
				for id, run := range wantRuns {
					if last := saved[id]; run.Input != last.Input || run.Status != last.Status || !reflect.DeepEqual(run.Result, last.Result) {
						t.Fatalf("seed %d，第 %d 步：%s 與最後一次儲存的內容不同", seed, step, id)
					}
				}
				maps.DeleteFunc(wantRuns, func(_ string, run domain.Run) bool { return volatileRun(run) })
				maps.DeleteFunc(wantUsage, func(_ string, value runUsageSnapshot) bool { return value.SessionID == volatile })
				repository = openRuns(t, dir)
				repository.retention = 12
				if !reflect.DeepEqual(listedRuns(t, repository), wantRuns) || !reflect.DeepEqual(repository.usage, wantUsage) {
					t.Fatalf("seed %d，第 %d 步：重新開啟後的內容不同", seed, step)
				}
			}
			if step%10 != 9 {
				continue
			}
			if text := fileText(t, repository.filePath) + fileText(t, repository.journalPath()); strings.Contains(text, volatile) {
				t.Fatalf("seed %d，第 %d 步：記憶體隔離對話寫進了檔案", seed, step)
			}
		}
	}
}

// 儲存一筆只附加這一筆；到達上限才重寫整份。
func TestRunJournalWritesOnlyTheChange(t *testing.T) {
	repository := openRuns(t, t.TempDir())
	saveRuns(t, repository, finishedRun("run_0", "session_a", 0))
	before := fileText(t, repository.filePath)
	saveRuns(t, repository, finishedRun("run_1", "session_a", 1), finishedRun("run_2", "session_a", 2))
	if fileText(t, repository.filePath) != before {
		t.Error("一般儲存不應重寫 runs.json")
	}
	journal := fileText(t, repository.journalPath())
	if strings.Count(journal, "\n") != 3 || strings.Contains(journal, "run_0") || int64(len(journal)) != repository.journaled {
		t.Errorf("異動檔應只有標頭與兩筆變更：%q", journal)
	}
	large := finishedRun("run_3", "session_a", 3)
	large.Input = strings.Repeat("x", runJournalLimit/4)
	for range 40 {
		saveRuns(t, repository, large)
		if size := len(fileText(t, repository.journalPath())); size > runJournalLimit+len(large.Input)+1024 {
			t.Fatalf("異動檔超過上限：%d", size)
		}
	}
	if !strings.Contains(fileText(t, repository.filePath), "run_3") {
		t.Error("到達上限後應併回 runs.json")
	}
}

// 併回之後、刪除異動檔之前中斷，或由舊版本改寫過 runs.json，都不能套用先前的異動。
func TestStaleRunJournalIsIgnored(t *testing.T) {
	dir := t.TempDir()
	repository := openRuns(t, dir)
	saveRuns(t, repository, finishedRun("run_keep", "session_a", 0), finishedRun("run_gone", "session_b", 1))
	stale := fileText(t, repository.journalPath())
	if !strings.Contains(stale, "run_gone") {
		t.Fatalf("前置狀態不符：%q", stale)
	}
	if _, err := repository.DeleteSession(context.Background(), "session_b"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(repository.journalPath()); !os.IsNotExist(err) {
		t.Errorf("刪除對話後不應留下異動檔：%v", err)
	}
	if err := os.WriteFile(repository.journalPath(), []byte(stale), 0o640); err != nil {
		t.Fatal(err)
	}
	repository = openRuns(t, dir)
	if _, ok := repository.runs["run_gone"]; ok || len(repository.runs) != 1 {
		t.Fatalf("已刪除的 Run 復原了：%v", slices.Collect(maps.Keys(repository.runs)))
	}
	saveRuns(t, repository, finishedRun("run_new", "session_a", 2))
	if journal := fileText(t, repository.journalPath()); strings.Contains(journal, "run_gone") {
		t.Error("新的異動接在舊內容後面")
	}
	if repository = openRuns(t, dir); len(repository.runs) != 2 {
		t.Errorf("重新開啟後有 %d 筆，應為 2 筆", len(repository.runs))
	}
}

// 正常關閉後，runs.json 單獨就是完整紀錄，舊版本可以直接讀取。
func TestCompactedRunFileIsCompleteForOlderVersions(t *testing.T) {
	dir := t.TempDir()
	repository := openRuns(t, dir)
	runs, usage := sampleRunStore(5)
	for _, id := range slices.Sorted(maps.Keys(runs)) {
		saveRuns(t, repository, runs[id])
	}
	if err := repository.Compact(); err != nil {
		t.Fatal(err)
	}
	var legacy legacyRunFile
	if err := json.Unmarshal([]byte(fileText(t, repository.filePath)), &legacy); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(legacy.Runs, runs) || !reflect.DeepEqual(legacy.Usage, usage) {
		t.Error("舊版本讀到的內容不完整")
	}
	entries, err := os.ReadDir(filepath.Dir(repository.filePath))
	if err != nil || len(entries) != 1 {
		t.Errorf("關閉後只應留下 runs.json：%v %v", entries, err)
	}
	before, _ := os.Stat(repository.filePath)
	if err := repository.Compact(); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(repository.filePath); !os.SameFile(before, after) {
		t.Error("沒有異動時不應重寫")
	}
}

// 程式中斷時，最後一行可能沒有寫完：先前的內容仍然有效，未完成的 Run 照常標記為中斷。
func TestRunJournalSurvivesAnInterruptedWrite(t *testing.T) {
	dir := t.TempDir()
	repository := openRuns(t, dir)
	running := finishedRun("run_b", "session_a", 1)
	running.Status, running.CompletedAt = domain.RunStatusRunning, nil
	saveRuns(t, repository, finishedRun("run_a", "session_a", 0), finishedRun("run_c", "session_a", 2), running)
	complete := fileText(t, repository.journalPath())
	saveRuns(t, repository, finishedRun("run_b", "session_a", 1))
	full := fileText(t, repository.journalPath())
	snapshot := fileText(t, repository.filePath)
	for _, length := range []int{len(complete), len(complete) + 1, len(complete) + 40, len(full) - 1} {
		if err := os.WriteFile(repository.filePath, []byte(snapshot), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(repository.journalPath(), []byte(full[:length]), 0o640); err != nil {
			t.Fatal(err)
		}
		reopened := openRuns(t, dir)
		if run := reopened.runs["run_b"]; len(reopened.runs) != 3 || run.Status != domain.RunStatusFailed || run.Error == nil || run.Error.Code != "server_restarted" {
			t.Errorf("保留 %d 位元組：%d 筆，run_b 為 %s", length, len(reopened.runs), run.Status)
		}
	}
	// 即使沒有未完成的 Run，也不能接著殘缺的內容寫入。
	if err := os.WriteFile(repository.filePath, []byte(snapshot), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repository.journalPath(), []byte(full+`{"run":{"id":"run_d`), 0o640); err != nil {
		t.Fatal(err)
	}
	reopened := openRuns(t, dir)
	saveRuns(t, reopened, finishedRun("run_e", "session_a", 5))
	if reopened = openRuns(t, dir); len(reopened.runs) != 4 || reopened.runs["run_e"].ID == "" {
		t.Errorf("殘缺尾筆之後的儲存遺失：%v", slices.Sorted(maps.Keys(reopened.runs)))
	}
	// 完整但無法解讀的內容代表檔案損壞，與 runs.json 損壞一樣停止，不默默略過。
	damaged := strings.Replace(full, `{"run"`, `{"run`, 1)
	_ = os.WriteFile(repository.filePath, []byte(snapshot), 0o640)
	_ = os.WriteFile(repository.journalPath(), []byte(damaged), 0o640)
	if _, err := NewRunRepository(dir); err == nil {
		t.Error("損壞的異動檔應回報錯誤")
	}
}

// 執行中異動檔被移除或改動時，改以記憶體中的狀態重寫，不會遺漏任何一筆；全文見 TestRunContentChangedOutsideTheProgram。
func TestRunJournalChangedOutsideTheProgram(t *testing.T) {
	for name, change := range map[string]func(string) error{
		"移除": os.Remove,
		"截短": func(path string) error { return os.Truncate(path, 10) },
		"附加": func(path string) error {
			return os.WriteFile(path, []byte(strings.Repeat("x", 9000)), 0o640)
		},
	} {
		dir := t.TempDir()
		repository := openRuns(t, dir)
		saveRuns(t, repository, finishedRun("run_a", "session_a", 0), finishedRun("run_b", "session_a", 1))
		if err := change(repository.journalPath()); err != nil {
			t.Fatal(err)
		}
		saveRuns(t, repository, finishedRun("run_c", "session_a", 2))
		if reopened := openRuns(t, dir); len(reopened.runs) != 3 {
			t.Errorf("%s：重新開啟後有 %d 筆，應為 3 筆", name, len(reopened.runs))
		}
	}
}

// 思考內容與續接狀態不寫入檔案；目前程序仍可讀到思考內容。舊檔案裡的在下次重寫時移除。
func TestRunFilesOmitReasoningAndContinuation(t *testing.T) {
	dir := t.TempDir()
	repository := openRuns(t, dir)
	run := finishedRun("run_a", "session_a", 0)
	run.Result = &domain.RunResult{Message: domain.Message{ID: "m", Role: "assistant", Content: "回答", Reasoning: "內部思考", Continuation: &domain.ModelContinuation{Protocol: "p", Items: []json.RawMessage{json.RawMessage(`{"signature":"續接狀態"}`)}}}}
	saveRuns(t, repository, run)
	later := run
	later.ID = "run_b"
	saveRuns(t, repository, later)
	check := func(step string) {
		t.Helper()
		text := fileText(t, repository.filePath) + fileText(t, repository.journalPath())
		if strings.Contains(text, "內部思考") || strings.Contains(text, "續接狀態") || strings.Count(text, "回答") != 2 {
			t.Errorf("%s：%s", step, text)
		}
	}
	check("整份與異動檔")
	if got, err := repository.Get(context.Background(), "run_b"); err != nil || got.Result.Message.Reasoning != "內部思考" {
		t.Errorf("目前程序應仍可讀到思考內容：%+v %v", got.Result, err)
	}
	old, err := json.Marshal(legacyRunFile{Version: runFileVersion, Runs: map[string]domain.Run{"run_a": run, "run_b": later}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repository.filePath, old, 0o640); err != nil {
		t.Fatal(err)
	}
	repository = openRuns(t, dir)
	if message := listedRuns(t, repository)["run_a"].Result.Message; message.Reasoning != "" || message.Continuation != nil || message.Content != "回答" {
		t.Errorf("舊檔案讀入後仍保留：%+v", message)
	}
	saveRuns(t, repository, later)
	check("舊檔案重寫後")
}
