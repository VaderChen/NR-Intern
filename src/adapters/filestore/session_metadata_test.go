package filestore

import (
	"AgenticService/src/domain"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func metadataFixture(t *testing.T) (*SessionRepository, domain.Session, string) {
	t.Helper()
	repository, err := NewSessionRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := repository.Create(t.Context(), "agent", domain.CreateSessionInput{Title: "原本的標題", Pinned: true, Metadata: map[string]any{"memory_scope": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	return repository, session, filepath.Join(repository.root, session.ID, sessionMetadataFile)
}

// 內容沒變就不重讀；把檔案換成無法讀取的權限也讀得到，才證明真的沒有開檔。
func TestSessionMetadataIsNotReadAgainUntilItChanges(t *testing.T) {
	repository, session, path := metadataFixture(t)
	first, err := repository.Get(t.Context(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(repository.metadata.items) != 1 {
		t.Fatalf("保留了 %d 筆", len(repository.metadata.items))
	}
	cached := repository.metadata.items[path]
	cached.session.Title = "記憶體內的標題"
	repository.metadata.items[path] = cached
	if second, err := repository.Get(t.Context(), session.ID); err != nil || second.Title != "記憶體內的標題" {
		t.Fatalf("沒有使用保留的內容：%q %v", second.Title, err)
	}
	delete(repository.metadata.items, path)
	if again, err := repository.Get(t.Context(), session.ID); err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("重新讀取的結果不同：%+v %+v %v", first, again, err)
	}
}

// 其他程式直接改檔案，不論是換成新檔、原地覆寫或只改時間，下一次讀取都要看到。
func TestSessionMetadataNoticesExternalChanges(t *testing.T) {
	repository, session, path := metadataFixture(t)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	title := func() string {
		t.Helper()
		value, err := repository.Get(t.Context(), session.ID)
		if err != nil {
			t.Fatal(err)
		}
		return value.Title
	}
	write := func(name, title string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(fmt.Sprintf(`{"id":%q,"agent_id":"agent","title":%q}`, session.ID, title)), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if got := title(); got != "原本的標題" {
		t.Fatal(got)
	}
	write(path+".new", "換成新檔")
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if got := title(); got != "換成新檔" {
		t.Errorf("換檔後仍是 %q", got)
	}
	write(path, "原地覆寫長度不同")
	if got := title(); got != "原地覆寫長度不同" {
		t.Errorf("覆寫後仍是 %q", got)
	}
	// 長度相同，只有修改時間不同。
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	write(path, "原地覆寫長度一樣")
	if err := os.Chtimes(path, time.Time{}, info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := title(); got != "原地覆寫長度一樣" {
		t.Errorf("長度相同的覆寫沒有被發現：%q", got)
	}
	if err := os.WriteFile(path, []byte("{"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Get(t.Context(), session.ID); err == nil {
		t.Error("損壞的檔案沒有回報錯誤")
	}
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	if got := title(); got != "原本的標題" {
		t.Errorf("還原後是 %q", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Get(t.Context(), session.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("檔案刪除後應為找不到：%v", err)
	}
	if len(repository.metadata.items) != 0 {
		t.Error("已不存在的檔案仍保留內容")
	}
}

// 寫入與刪除直接移除保留的內容，不依賴檔案時間的精確度。
func TestSessionMetadataForgetsOwnWrites(t *testing.T) {
	repository, session, path := metadataFixture(t)
	if _, err := repository.Get(t.Context(), session.ID); err != nil {
		t.Fatal(err)
	}
	session.Title = "更新後的標題"
	if err := repository.Update(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if _, kept := repository.metadata.items[path]; kept {
		t.Error("更新後仍保留舊內容")
	}
	if value, err := repository.Get(t.Context(), session.ID); err != nil || value.Title != "更新後的標題" {
		t.Errorf("更新後讀到 %q：%v", value.Title, err)
	}
	if err := repository.Delete(t.Context(), session.ID); err != nil {
		t.Fatal(err)
	}
	if len(repository.metadata.items) != 0 {
		t.Error("刪除對話後仍保留內容")
	}
}

// 呼叫端會直接改寫 Metadata（例如加上 Project 允許的路徑），不能影響之後的讀取。
func TestSessionMetadataIsNotSharedWithCallers(t *testing.T) {
	repository, session, _ := metadataFixture(t)
	for range 3 { // 第一次來自檔案，之後來自保留的內容。
		value, err := repository.Get(t.Context(), session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if value.Metadata["memory_scope"] != "a" || value.Metadata["sandbox_roots"] != nil || value.PinnedAt == nil || value.PinnedAt.IsZero() {
			t.Fatalf("內容被先前的呼叫端改掉：%+v", value)
		}
		value.Metadata["sandbox_roots"] = []string{"/"}
		delete(value.Metadata, "memory_scope")
		*value.PinnedAt = time.Time{}
	}
}

func TestSessionMetadataStopsGrowing(t *testing.T) {
	repository, session, path := metadataFixture(t)
	for index := range maxCachedSessions {
		if repository.metadata.items == nil {
			repository.metadata.items = map[string]cachedSession{}
		}
		repository.metadata.items[fmt.Sprint(index)] = cachedSession{}
	}
	if value, err := repository.Get(t.Context(), session.ID); err != nil || value.ID != session.ID {
		t.Fatalf("滿了之後讀取失敗：%v", err)
	}
	if _, kept := repository.metadata.items[path]; kept || len(repository.metadata.items) != maxCachedSessions {
		t.Errorf("超過上限：%d 筆", len(repository.metadata.items))
	}
}
