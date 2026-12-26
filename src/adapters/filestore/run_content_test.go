package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"AgenticService/src/domain"
)

func answeredRun(id string, at int) domain.Run {
	run := finishedRun(id, "session_a", at)
	run.IdempotencyKey = "key_" + id
	run.Metadata = map[string]any{"來源": "測試"}
	run.Usage = &domain.RunUsage{InputTokens: at, TotalTokens: at + 1}
	usage := *run.Usage
	run.Result = &domain.RunResult{Message: domain.Message{ID: "m_" + id, Role: "assistant", Content: "回答 " + id + strings.Repeat(" <內容>\u2028", 50)}, Usage: &usage}
	return run
}

// 已結束的 Run 不在記憶體保留全文，但每一種讀取方式都必須得到完整內容，不論它位於哪一個檔案。
func TestFinishedRunContentIsReadFromDisk(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	repository := openRuns(t, dir)
	want := map[string]domain.Run{}
	for index, id := range []string{"run_a", "run_b", "run_c"} {
		want[id] = answeredRun(id, index)
		saveRuns(t, repository, want[id])
	}
	failed := finishedRun("run_failed", "session_a", 9)
	failed.Status, failed.Error = domain.RunStatusFailed, &domain.RunError{Code: "x", Message: "失敗", Retryable: true}
	want[failed.ID] = failed
	saveRuns(t, repository, failed)
	check := func(step string) {
		t.Helper()
		for id, run := range repository.runs {
			if run.Input != "" || run.Result != nil {
				t.Errorf("%s：%s 的全文仍在記憶體", step, id)
			}
			if got, err := repository.Get(ctx, id); err != nil || !reflect.DeepEqual(got, want[id]) {
				t.Errorf("%s：Get(%s) 不同：%v", step, id, err)
			}
		}
		if got := listedRuns(t, repository); !reflect.DeepEqual(got, want) {
			t.Errorf("%s：List 不同", step)
		}
		if got, err := repository.FindByIdempotencyKey(ctx, "session_a", "key_run_b"); err != nil || !reflect.DeepEqual(got, want["run_b"]) {
			t.Errorf("%s：FindByIdempotencyKey 不同：%v", step, err)
		}
		if got, err := repository.ListByStatus(ctx, "", []domain.RunStatus{domain.RunStatusRunning, domain.RunStatusFailed}); err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], want["run_failed"]) {
			t.Errorf("%s：ListByStatus 不同：%+v %v", step, got, err)
		}
		if got, err := repository.ListByStatus(ctx, "session_x", nil); err != nil || got == nil || len(got) != 0 {
			t.Errorf("%s：沒有相符的項目時應為空列表：%v %v", step, got, err)
		}
		states, err := repository.ListStates(ctx, "session_a")
		if err != nil || len(states) != len(want) || states[0].ID != "run_failed" || states[0].Error == nil {
			t.Fatalf("%s：ListStates 不同：%+v %v", step, states, err)
		}
		for _, state := range states {
			if state.Input != "" || state.Result != nil || state.Status != want[state.ID].Status || !reflect.DeepEqual(state.Usage, want[state.ID].Usage) {
				t.Errorf("%s：ListStates 的 %s 不符：%+v", step, state.ID, state)
			}
		}
	}
	check("儲存後")
	repository = openRuns(t, dir)
	check("由異動檔載入")
	for _, step := range []string{"第一次整理", "原樣搬移"} {
		if err := repository.persistLocked(); err != nil {
			t.Fatal(err)
		}
		check(step)
	}
	compact := fileText(t, repository.filePath)
	repository = openRuns(t, dir)
	check("由 runs.json 載入")
	// 舊版本以縮排格式寫出，位置前後都有空白。
	var legacy legacyRunFile
	if err := json.Unmarshal([]byte(compact), &legacy); err != nil {
		t.Fatal(err)
	}
	indented, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repository.filePath, indented, 0o640); err != nil {
		t.Fatal(err)
	}
	repository = openRuns(t, dir)
	check("由縮排格式載入")
	if err := repository.persistLocked(); err != nil {
		t.Fatal(err)
	}
	check("縮排格式整理後")
	if text := fileText(t, repository.filePath); strings.Count(text, "\n") != strings.Count(compact, "\n") {
		t.Error("整理後應恢復為每筆一行")
	}
}

// 執行緒仍在收尾的 Run 會反覆讀寫，全文留在記憶體，結束後才移出。
func TestRunContentStaysInMemoryUntilReleased(t *testing.T) {
	ctx := context.Background()
	repository := openRuns(t, t.TempDir())
	repository.ProtectRun("run_a")
	run := answeredRun("run_a", 1)
	run.Result.Message.Reasoning = "思考"
	active := run
	active.Status, active.Result = domain.RunStatusRunning, nil
	saveRuns(t, repository, active)
	if repository.runs["run_a"].Input == "" {
		t.Error("執行中的 Run 應留在記憶體")
	}
	if states, err := repository.ListStates(ctx, ""); err != nil || len(states) != 1 || states[0].Input != "" {
		t.Errorf("ListStates 不應帶有全文：%+v %v", states, err)
	}
	saveRuns(t, repository, run)
	if repository.runs["run_a"].Result == nil {
		t.Error("尚未收尾的 Run 應留在記憶體")
	}
	repository.ReleaseRun("run_a")
	if repository.runs["run_a"].Result != nil {
		t.Error("收尾後應移出記憶體")
	}
	// 補寫用量是「讀出、修改、存回」，不可遺失全文與思考內容。
	for range 2 {
		got, err := repository.Get(ctx, "run_a")
		if err != nil || !reflect.DeepEqual(got, run) {
			t.Fatalf("內容不同：%+v %v", got, err)
		}
		saveRuns(t, repository, got)
		// 重寫整份檔案時原樣搬移，不可因此失去只在記憶體的思考內容。
		if err := repository.persistLocked(); err != nil {
			t.Fatal(err)
		}
	}
	run.Result = nil
	saveRuns(t, repository, run)
	if got, err := repository.Get(ctx, "run_a"); err != nil || got.Result != nil || len(repository.reasoning) != 0 {
		t.Errorf("清除結果後仍有舊內容：%+v %v", got, err)
	}
}

// 執行期間檔案被外部改動時，不可把別的內容當成這個 Run；狀態與用量仍要保住，後續的 Run 也要能儲存。
func TestRunContentChangedOutsideTheProgram(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(string) error{
		"移除": os.Remove,
		"清空": func(path string) error { return os.Truncate(path, 0) },
		"位移": func(path string) error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(path, append([]byte("          "), data...), 0o640)
		},
	} {
		dir := t.TempDir()
		repository := openRuns(t, dir)
		saveRuns(t, repository, answeredRun("run_a", 0), answeredRun("run_b", 1))
		if err := repository.Compact(); err != nil {
			t.Fatal(err)
		}
		if err := change(repository.filePath); err != nil {
			t.Fatal(err)
		}
		if _, err := repository.Get(ctx, "run_a"); !errors.Is(err, errRunContentChanged) {
			t.Errorf("%s：應回報內容已改動，得到 %v", name, err)
		}
		if _, err := repository.List(ctx, ""); !errors.Is(err, errRunContentChanged) {
			t.Errorf("%s：列出全文時應回報錯誤，得到 %v", name, err)
		}
		if states, err := repository.ListStates(ctx, ""); err != nil || len(states) != 2 {
			t.Errorf("%s：狀態應仍可讀取：%d 筆 %v", name, len(states), err)
		}
		saveRuns(t, repository, answeredRun("run_c", 2))
		if err := repository.persistLocked(); err != nil {
			t.Fatal(err)
		}
		repository = openRuns(t, dir)
		runs := listedRuns(t, repository)
		if len(runs) != 3 || runs["run_a"].Usage == nil || runs["run_a"].Status != domain.RunStatusCompleted || runs["run_c"].Result == nil {
			t.Errorf("%s：重寫後應保住狀態與其他 Run：%+v", name, runs)
		}
	}
}

// 兩筆等長的內容互換後，JSON 仍然完整，只有編號能看出那不是這個 Run。
func TestRunContentIsCheckedAgainstItsID(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	repository := openRuns(t, dir)
	saveRuns(t, repository, answeredRun("run_a", 1), answeredRun("run_b", 1))
	if err := repository.Compact(); err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer("run_a", "run_b", "run_b", "run_a").Replace(fileText(t, repository.filePath))
	if err := os.WriteFile(repository.filePath, []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
	if got, err := repository.Get(ctx, "run_a"); !errors.Is(err, errRunContentChanged) {
		t.Errorf("讀到別的 Run：%+v %v", got, err)
	}
	if err := repository.persistLocked(); err != nil {
		t.Fatal(err)
	}
	for id, run := range listedRuns(t, openRuns(t, dir)) {
		if run.ID != id || run.Result != nil {
			t.Errorf("%s 存成別的 Run：%+v", id, run)
		}
	}
}

// 更新已結束的 Run 時剛好要重寫整份檔案，必須寫入新內容，不可搬移舊的那一份。
func TestRewriteUsesTheUpdatedRun(t *testing.T) {
	dir := t.TempDir()
	repository := openRuns(t, dir)
	run := answeredRun("run_a", 1)
	saveRuns(t, repository, run)
	run.Metadata = map[string]any{"更新": "之後"}
	repository.journaled = runJournalLimit
	saveRuns(t, repository, run)
	for _, current := range []*RunRepository{repository, openRuns(t, dir)} {
		if got := listedRuns(t, current)["run_a"]; !reflect.DeepEqual(got, run) {
			t.Errorf("存成舊內容：%+v", got)
		}
	}
}

// 重新啟動時標記為中斷的 Run，檔案與記憶體都要更新，並保留提問供重試。
func TestInterruptedRunKeepsItsContent(t *testing.T) {
	dir := t.TempDir()
	repository := openRuns(t, dir)
	run := finishedRun("run_a", "session_a", 1)
	run.Status, run.CompletedAt = domain.RunStatusRunning, nil
	saveRuns(t, repository, run)
	reopened := openRuns(t, dir)
	if got := listedRuns(t, reopened)["run_a"]; got.Status != domain.RunStatusFailed || got.Input != run.Input || got.Error == nil {
		t.Errorf("內容不同：%+v", got)
	}
	if text := fileText(t, reopened.filePath); !strings.Contains(text, "server_restarted") || !strings.Contains(text, run.Input) {
		t.Errorf("檔案沒有更新：%s", text)
	}
}

// 只在記憶體的思考內容，數量不可隨淘汰或刪除的 Run 累積。
func TestReasoningIsDroppedWithItsRun(t *testing.T) {
	repository := openRuns(t, t.TempDir())
	for index := range defaultRunRetention + 5 {
		run := answeredRun(fmt.Sprintf("run_%04d", index), index)
		run.Result.Message.Reasoning = "思考"
		saveRuns(t, repository, run)
	}
	if len(repository.runs) != defaultRunRetention || len(repository.reasoning) != defaultRunRetention || len(repository.places) != defaultRunRetention {
		t.Errorf("淘汰後：%d 個 Run、%d 份思考內容、%d 個位置", len(repository.runs), len(repository.reasoning), len(repository.places))
	}
	if _, err := repository.DeleteSession(context.Background(), "session_a"); err != nil {
		t.Fatal(err)
	}
	if len(repository.runs) != 0 || len(repository.reasoning) != 0 || len(repository.places) != 0 {
		t.Errorf("刪除後仍有 %d、%d、%d", len(repository.runs), len(repository.reasoning), len(repository.places))
	}
}

// 異動檔含提問與回覆；刪除對話時若清不掉，必須回報，並在再次刪除時重試。
func TestDeleteSessionReportsALeftoverJournal(t *testing.T) {
	ctx := context.Background()
	repository := openRuns(t, t.TempDir())
	saveRuns(t, repository, answeredRun("run_a", 1))
	if err := repository.Compact(); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(repository.journalPath(), "blocker")
	if err := os.MkdirAll(blocker, 0o750); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := repository.DeleteSession(ctx, "session_a"); err == nil {
			t.Error("異動檔仍在時應回報錯誤")
		}
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.DeleteSession(ctx, "session_a"); err != nil {
		t.Error(err)
	}
}

// 儲存失敗時保留前一個狀態，包括只存在檔案裡的全文。
func TestFailedSaveKeepsTheStoredContent(t *testing.T) {
	ctx := context.Background()
	repository := openRuns(t, t.TempDir())
	run := answeredRun("run_a", 1)
	saveRuns(t, repository, run)
	repository.journaled = runJournalLimit // 讓下一次儲存重寫整份檔案。
	blocker := repository.filePath + ".tmp"
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o750); err != nil {
		t.Fatal(err)
	}
	changed := run
	changed.Input = "沒有存成"
	if err := repository.Save(ctx, changed); err == nil {
		t.Fatal("應回報寫入失敗")
	}
	if got, err := repository.Get(ctx, "run_a"); err != nil || !reflect.DeepEqual(got, run) {
		t.Errorf("失敗後內容不同：%+v %v", got, err)
	}
}
