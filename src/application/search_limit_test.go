package application

import (
	"context"
	"fmt"
	"testing"

	"AgenticService/src/adapters/filestore"
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
)

// searchEngine 記錄搜尋實際讀取了幾個對話。
type searchEngine struct {
	*fakeEngine
	reads int
}

func (e *searchEngine) ListMessages(_ context.Context, sessionID string) ([]domain.Message, error) {
	e.reads++
	return []domain.Message{{ID: sessionID + "-1", Content: "合成的 Report 內容"}, {ID: sessionID + "-2", Content: "其他"}}, nil
}

func TestGlobalSearchStopsReadingWhenResultsAreFull(t *testing.T) {
	directory := t.TempDir()
	runs, err := filestore.NewRunRepository(directory)
	if err != nil {
		t.Fatal(err)
	}
	plans, err := filestore.NewPlanRepository(directory)
	if err != nil {
		t.Fatal(err)
	}
	engine := &searchEngine{fakeEngine: newFakeEngine()}
	for index := range 20 {
		id := fmt.Sprintf("session_%02d", index+100)
		engine.sessions[id] = domain.Session{ID: id, Title: "對話"}
	}
	registry, err := NewRegistry(engine)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{
		Registry: registry, Runs: runs, Events: fakeEvents{}, Projects: fakeProjects{},
		Workspaces: fakeWorkspaces{}, Providers: fakeProviders{}, Plans: plans,
		Permissions: lockedPolicy(), Logger: logging.Discard(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close(context.Background()) })

	results, err := service.GlobalSearch(t.Context(), "report", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 5 || engine.reads != 5 {
		t.Fatalf("取得 %d 筆，讀取了 %d 個對話；滿 5 筆後不應繼續讀取", len(results), engine.reads)
	}
	if results[0].Snippet != "合成的 Report 內容" {
		t.Fatalf("摘要不正確：%q", results[0].Snippet)
	}
	engine.reads = 0
	if results, err = service.GlobalSearch(t.Context(), "不存在", 5); err != nil || len(results) != 0 || engine.reads != len(engine.sessions) {
		t.Fatalf("沒有結果時必須讀完全部對話：%d 筆、%d 個、%v", len(results), engine.reads, err)
	}
}
