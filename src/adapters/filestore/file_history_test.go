package filestore

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fileHistoryFixture struct {
	t                *testing.T
	repository       *FileHistoryRepository
	data, root, home string
}

const fileHistorySession = "session_history"

func newFileHistoryFixture(t *testing.T) *fileHistoryFixture {
	t.Helper()
	data := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(data, "sessions", fileHistorySession)
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatal(err)
	}
	fixture := &fileHistoryFixture{t: t, data: data, root: root, home: home}
	fixture.reopen()
	return fixture
}

func (f *fileHistoryFixture) reopen() {
	f.t.Helper()
	repository, err := NewFileHistoryRepository(f.data)
	if err != nil {
		f.t.Fatal(err)
	}
	f.repository = repository
}

func (f *fileHistoryFixture) path(name string) string { return filepath.Join(f.root, name) }

// write 模擬工具：先保存原本的內容，再寫入。
func (f *fileHistoryFixture) write(run, name, content string) {
	f.t.Helper()
	if err := f.repository.BeforeWrite(context.Background(), fileHistorySession, run, f.path(name), []byte(content)); err != nil {
		f.t.Fatal(err)
	}
	f.edit(name, content)
}

// edit 模擬其他程式直接修改。
func (f *fileHistoryFixture) edit(name, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(name)), 0o750); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(name), []byte(content), 0o640); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fileHistoryFixture) restore(run string, apply, changed bool) (domain.FileRestore, string) {
	f.t.Helper()
	result, err := f.repository.Restore(context.Background(), domain.FileRestoreInput{SessionID: fileHistorySession, RunID: run, Roots: []string{"", f.root}, Apply: apply, IncludeChanged: changed})
	if err != nil {
		f.t.Fatal(err)
	}
	states := make([]string, 0, len(result.Files))
	for _, file := range result.Files {
		states = append(states, filepath.Base(file.Path)+":"+file.Action+":"+file.State)
	}
	return result, strings.Join(states, " ")
}

func (f *fileHistoryFixture) expect(want map[string]string) {
	f.t.Helper()
	for name, content := range want {
		data, err := os.ReadFile(f.path(name))
		if content == "" {
			if !errors.Is(err, os.ErrNotExist) {
				f.t.Errorf("%s 應該不存在：%q %v", name, data, err)
			}
			continue
		}
		if err != nil || string(data) != content {
			f.t.Errorf("%s = %q（%v），預期 %q", name, data, err, content)
		}
	}
}

func TestFileHistoryRestoresAndUndoes(t *testing.T) {
	f := newFileHistoryFixture(t)
	f.edit("a.txt", "原本")
	if err := os.Chmod(f.path("a.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write("run_1", "a.txt", "第一輪")
	f.write("run_1", "a.txt", "第一輪之二")
	f.write("run_1", "sub/new.txt", "新檔")
	f.write("run_2", "a.txt", "第二輪")
	f.write("run_2", "b.txt", "第二輪新檔")

	if _, states := f.restore("run_1", false, false); states != "a.txt:restore:ready b.txt:delete:ready new.txt:delete:ready" {
		t.Errorf("預覽：%s", states)
	}
	f.expect(map[string]string{"a.txt": "第二輪", "b.txt": "第二輪新檔", "sub/new.txt": "新檔"})

	// 同一輪只在第一次寫入前保存：原本，以及兩輪之間的「第一輪之二」。
	if entries, _ := os.ReadDir(filepath.Join(f.home, FileHistoryDirectory)); len(entries) != 3 {
		t.Errorf("保存了不需要的內容：%v", entries)
	}

	// 只還原最後一輪；重新啟動後紀錄仍在。
	f.reopen()
	last, states := f.restore("run_2", true, false)
	if states != "a.txt:restore:done b.txt:delete:done" || !strings.HasPrefix(last.RestoreID, "restore_") {
		t.Errorf("還原最後一輪：%s %q", states, last.RestoreID)
	}
	f.expect(map[string]string{"a.txt": "第一輪之二", "b.txt": "", "sub/new.txt": "新檔"})

	// 取消這次還原。
	if _, states := f.restore(last.RestoreID, true, false); states != "a.txt:restore:done b.txt:restore:done" {
		t.Errorf("取消還原：%s", states)
	}
	f.expect(map[string]string{"a.txt": "第二輪", "b.txt": "第二輪新檔"})

	// 還原到最初；權限一併還原，已刪除的上層目錄會重新建立。
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:done b.txt:delete:done new.txt:delete:done" {
		t.Errorf("還原到最初：%s", states)
	}
	f.expect(map[string]string{"a.txt": "原本", "b.txt": "", "sub/new.txt": ""})
	if info, err := os.Stat(f.path("a.txt")); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("權限沒有還原：%v %v", info.Mode(), err)
	}
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:unchanged b.txt:delete:unchanged new.txt:delete:unchanged" {
		t.Errorf("再次還原：%s", states)
	}
	if entries, _ := os.ReadDir(f.root); len(entries) != 2 {
		t.Errorf("留下暫存檔：%v", entries)
	}
}

func TestFileHistoryRecreatesMissingDirectories(t *testing.T) {
	f := newFileHistoryFixture(t)
	f.edit("deep/dir/a.txt", "原本")
	f.write("run_1", "deep/dir/a.txt", "改過")
	if err := os.RemoveAll(f.path("deep")); err != nil {
		t.Fatal(err)
	}
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:changed" {
		t.Errorf("檔案被移除後：%s", states)
	}
	if _, states := f.restore("run_1", true, true); states != "a.txt:restore:done" {
		t.Errorf("同意後：%s", states)
	}
	f.expect(map[string]string{"deep/dir/a.txt": "原本"})
}

// 工具寫入之後又被改過的檔案必須另外同意；同意後目前的內容仍可取回。
func TestFileHistoryKeepsLaterEdits(t *testing.T) {
	f := newFileHistoryFixture(t)
	f.edit("a.txt", "原本")
	f.write("run_1", "a.txt", "工具")
	f.write("run_1", "new.txt", "工具新檔")
	f.edit("a.txt", "使用者改過")
	f.edit("new.txt", "使用者接著寫")
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:changed new.txt:delete:changed" {
		t.Errorf("未同意：%s", states)
	}
	f.expect(map[string]string{"a.txt": "使用者改過", "new.txt": "使用者接著寫"})
	result, states := f.restore("run_1", true, true)
	if states != "a.txt:restore:done new.txt:delete:done" {
		t.Errorf("同意後：%s", states)
	}
	f.expect(map[string]string{"a.txt": "原本", "new.txt": ""})
	f.restore(result.RestoreID, true, false)
	f.expect(map[string]string{"a.txt": "使用者改過", "new.txt": "使用者接著寫"})
}

// 兩次執行之間由使用者改過時，還原會連同那次修改一起蓋掉，因此同樣要另外同意。
func TestFileHistoryNoticesEditsBetweenRuns(t *testing.T) {
	f := newFileHistoryFixture(t)
	f.edit("a.txt", "原本")
	f.write("run_1", "a.txt", "第一輪")
	f.write("run_1", "b.txt", "新檔")
	f.write("run_2", "b.txt", "第二輪新檔")
	f.edit("a.txt", "第一輪與使用者的修改")
	f.write("run_2", "a.txt", "第二輪與使用者的修改")
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:changed b.txt:delete:done" {
		t.Fatalf("還原到第一輪之前：%s", states)
	}
	f.expect(map[string]string{"a.txt": "第二輪與使用者的修改", "b.txt": ""})
	// 只還原第二輪時，使用者的修改會保留，不需要同意。
	if _, states := f.restore("run_2", true, false); !strings.Contains(states, "a.txt:restore:done") {
		t.Fatalf("還原到第二輪之前：%s", states)
	}
	f.expect(map[string]string{"a.txt": "第一輪與使用者的修改"})
	if result, states := f.restore("run_1", true, true); !strings.Contains(states, "a.txt:restore:done") || result.Files[0].Reason == "" {
		t.Fatalf("同意後還原：%s", states)
	}
	f.expect(map[string]string{"a.txt": "原本"})
}

func TestFileHistoryStaysInsideRoots(t *testing.T) {
	f := newFileHistoryFixture(t)
	outside := t.TempDir()
	victim := filepath.Join(outside, "a.txt")
	if err := os.WriteFile(victim, []byte("外部"), 0o640); err != nil {
		t.Fatal(err)
	}
	f.edit("dir/a.txt", "原本")
	f.write("run_1", "dir/a.txt", "外部")
	f.edit("link.txt", "原本")
	f.write("run_1", "link.txt", "外部")
	if err := os.RemoveAll(f.path("dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.path("dir")); err != nil {
		t.Skip("無法建立符號連結")
	}
	_ = os.Remove(f.path("link.txt"))
	_ = os.Symlink(victim, f.path("link.txt"))
	if _, states := f.restore("run_1", true, true); states != "a.txt:restore:unavailable link.txt:restore:unavailable" {
		t.Errorf("連結：%s", states)
	}
	if data, _ := os.ReadFile(victim); string(data) != "外部" {
		t.Errorf("改到工作目錄之外：%q", data)
	}
	// 專案已移除這個目錄。
	result, err := f.repository.Restore(context.Background(), domain.FileRestoreInput{SessionID: fileHistorySession, RunID: "run_1", Roots: []string{outside}, Apply: true, IncludeChanged: true})
	if err != nil || slices.ContainsFunc(result.Files, func(file domain.FileRestoreItem) bool { return file.State != domain.FileRestoreUnavailable }) {
		t.Errorf("目錄不在範圍：%+v %v", result.Files, err)
	}
	// 根目錄本身是連結時，仍要能找到檔案。
	alias := filepath.Join(outside, "alias")
	if err := os.Symlink(f.root, alias); err != nil {
		t.Fatal(err)
	}
	f.edit("plain.txt", "原本")
	f.write("run_2", "plain.txt", "工具")
	if result, err := f.repository.Restore(context.Background(), domain.FileRestoreInput{SessionID: fileHistorySession, RunID: "run_2", Roots: []string{alias}, Apply: true}); err != nil || result.Files[0].State != domain.FileRestoreDone {
		t.Errorf("根目錄是連結：%+v %v", result.Files, err)
	}
	f.expect(map[string]string{"plain.txt": "原本"})
}

func TestFileHistoryLimitsStorage(t *testing.T) {
	f := newFileHistoryFixture(t)
	state, err := f.repository.state(fileHistorySession, true)
	if err != nil {
		t.Fatal(err)
	}
	state.fileLimit, state.maximum = 100, 400
	f.edit("large.txt", strings.Repeat("大", 200))
	f.write("run_0", "large.txt", "小")
	for index := range 8 {
		name := fmt.Sprintf("f%d.txt", index)
		f.edit(name, strings.Repeat(fmt.Sprint(index), 90))
		f.write(fmt.Sprintf("run_%d", index+1), name, "新")
		// 讓修改時間分得出先後。
		old := time.Now().Add(time.Duration(index-100) * time.Minute)
		_ = os.Chtimes(state.blob(hashBytes([]byte(strings.Repeat(fmt.Sprint(index), 90)))), old, old)
	}
	result, states := f.restore("run_0", false, false)
	if !strings.HasSuffix(states, "large.txt:restore:unavailable") || !strings.Contains(result.Files[8].Reason, "過大") {
		t.Errorf("過大的檔案：%s %q", states, result.Files[8].Reason)
	}
	if !strings.HasPrefix(states, "f0.txt:restore:unavailable") || !strings.Contains(states, "f7.txt:restore:ready") || !strings.Contains(result.Files[0].Reason, "上限") {
		t.Errorf("應移除最舊的內容並保留最新的：%s", states)
	}
	total := int64(0)
	entries, _ := os.ReadDir(filepath.Join(f.home, FileHistoryDirectory))
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && entry.Name() != fileHistoryRecords {
			total += info.Size()
		}
	}
	if total > 400 || total != state.stored {
		t.Errorf("保存 %d bytes，記錄 %d", total, state.stored)
	}
	// 目前的內容過大而無法保存時不可覆寫：這次還原會無法取消。
	f.edit("f7.txt", strings.Repeat("大", 200))
	if _, states := f.restore("run_8", true, true); states != "f7.txt:restore:failed" {
		t.Errorf("無法保存目前的內容：%s", states)
	}
	f.expect(map[string]string{"f7.txt": strings.Repeat("大", 200)})
	// 騰出空間時不可移除這次要寫回的內容，即使它是最舊的。
	f.edit("f7.txt", strings.Repeat("x", 90))
	old := time.Now().Add(-time.Hour * 1000)
	_ = os.Chtimes(state.blob(hashBytes([]byte(strings.Repeat("7", 90)))), old, old)
	if _, states := f.restore("run_8", true, true); states != "f7.txt:restore:done" {
		t.Errorf("容量不足：%s", states)
	}
	f.expect(map[string]string{"f7.txt": strings.Repeat("7", 90)})
}

func TestFileHistoryDetectsDamage(t *testing.T) {
	f := newFileHistoryFixture(t)
	directory := filepath.Join(f.home, FileHistoryDirectory)
	f.edit("a.txt", "原本")
	f.write("run_1", "a.txt", "工具")
	blob := filepath.Join(directory, hashBytes([]byte("原本")))
	if err := os.WriteFile(blob, []byte("竄改"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:failed" {
		t.Errorf("內容被改過：%s", states)
	}
	f.expect(map[string]string{"a.txt": "工具"})
	// 大小不同時在寫入之前就能發現；紀錄中的雜湊值不可指向其他檔案。
	if err := os.WriteFile(blob, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:unavailable" {
		t.Errorf("內容不完整：%s", states)
	}
	state, _ := f.repository.state(fileHistorySession, false)
	recordsInfo, err := os.Stat(filepath.Join(directory, fileHistoryRecords))
	if err != nil {
		t.Fatal(err)
	}
	if state.holds(savedFile{Exists: true, Hash: "../session.json"}) || state.holds(savedFile{Exists: true, Hash: fileHistoryRecords, Size: recordsInfo.Size()}) {
		t.Error("接受了不是雜湊值的名稱")
	}
	// 寫到一半的紀錄與暫存檔不影響其他檔案。
	records := filepath.Join(directory, fileHistoryRecords)
	file, err := os.OpenFile(records, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(`{"run":"run_2","path":"/x`)
	_ = file.Close()
	if err := os.WriteFile(filepath.Join(directory, unfinishedContentPrefix+"1"), []byte("半"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	f.edit("b.txt", "原本 b")
	f.write("run_3", "b.txt", "工具 b")
	if _, states := f.restore("run_3", true, false); states != "b.txt:restore:done" {
		t.Errorf("中斷之後：%s", states)
	}
	if _, err := os.Stat(filepath.Join(directory, unfinishedContentPrefix+"1")); !errors.Is(err, os.ErrNotExist) {
		t.Error("沒有清除中斷時留下的暫存檔")
	}
}

func TestFileHistoryReportsRestoredFilesOnce(t *testing.T) {
	f := newFileHistoryFixture(t)
	take := func() string {
		t.Helper()
		paths, err := f.repository.TakeRestored(context.Background(), fileHistorySession)
		if err != nil {
			t.Fatal(err)
		}
		for index := range paths {
			paths[index] = filepath.Base(paths[index])
		}
		return strings.Join(paths, " ")
	}
	if got := take(); got != "" {
		t.Errorf("沒有紀錄時：%q", got)
	}
	if _, err := os.Stat(filepath.Join(f.home, FileHistoryDirectory)); !errors.Is(err, os.ErrNotExist) {
		t.Error("只查詢時不應建立目錄")
	}
	f.edit("a.txt", "原本")
	f.write("run_1", "a.txt", "工具")
	f.write("run_1", "b.txt", "工具")
	f.restore("run_1", false, false)
	if got := take(); got != "" {
		t.Errorf("預覽不算還原：%q", got)
	}
	result, _ := f.restore("run_1", true, false)
	f.restore(result.RestoreID, true, false)
	f.reopen()
	if got := take(); got != "a.txt b.txt" {
		t.Errorf("重新啟動後：%q", got)
	}
	if got := take(); got != "" {
		t.Errorf("同一次還原重複回報：%q", got)
	}
	f.reopen()
	if got := take(); got != "" {
		t.Errorf("重新啟動後重複回報：%q", got)
	}
}

func TestFileHistoryRejectsInvalidInput(t *testing.T) {
	f := newFileHistoryFixture(t)
	ctx := context.Background()
	if err := f.repository.BeforeWrite(ctx, "../x", "run_1", f.path("a"), nil); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("對話 ID：%v", err)
	}
	if err := f.repository.BeforeWrite(ctx, fileHistorySession, "", f.path("a"), nil); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("Run ID：%v", err)
	}
	if err := f.repository.BeforeWrite(ctx, fileHistorySession, "run_1", "a", nil); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("相對路徑：%v", err)
	}
	// 對話已刪除時不可重新建立目錄。
	if err := f.repository.BeforeWrite(ctx, "session_deleted", "run_1", f.path("a"), nil); err == nil {
		t.Error("已刪除的對話應回報錯誤")
	}
	if _, err := os.Stat(filepath.Join(f.data, "sessions", "session_deleted")); !errors.Is(err, os.ErrNotExist) {
		t.Error("重新建立了已刪除的對話目錄")
	}
	f.write("run_1", "a.txt", "工具")
	if _, err := f.repository.Restore(ctx, domain.FileRestoreInput{SessionID: fileHistorySession, RunID: "run_9", Roots: []string{f.root}}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("沒有紀錄的 Run：%v", err)
	}
	f.repository.SetEnabled(false)
	f.edit("off.txt", "原本")
	f.write("run_2", "off.txt", "工具")
	if _, err := f.repository.Restore(ctx, domain.FileRestoreInput{SessionID: fileHistorySession, RunID: "run_2", Roots: []string{f.root}}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("停用後不應保存：%v", err)
	}
	if _, states := f.restore("run_1", true, false); states != "a.txt:delete:done" {
		t.Errorf("停用後仍可還原先前的檔案：%s", states)
	}
}

// 隔離專案的檔案內容只能留在 RAM disk，而且採用較低的上限。
func TestFileHistoryFollowsVolatileRoots(t *testing.T) {
	f := newFileHistoryFixture(t)
	volatile := t.TempDir()
	if err := os.MkdirAll(filepath.Join(volatile, fileHistorySession), 0o750); err != nil {
		t.Fatal(err)
	}
	f.repository.SetProjectRoots(fixedProjectRoots{root: volatile})
	f.edit("a.txt", "原本")
	f.write("run_1", "a.txt", "工具")
	if entries, _ := os.ReadDir(f.home); len(entries) != 0 {
		t.Errorf("寫入了一般資料目錄：%v", entries)
	}
	state, err := f.repository.state(fileHistorySession, false)
	if err != nil || state.maximum != maxSavedSessionBytesRAM || state.fileLimit != maxSavedFileBytesRAM {
		t.Errorf("上限：%+v %v", state, err)
	}
	if _, states := f.restore("run_1", true, false); states != "a.txt:restore:done" {
		t.Errorf("還原：%s", states)
	}
}

type fixedProjectRoots struct{ root string }

func (r fixedProjectRoots) RootFor(string) string     { return r.root }
func (r fixedProjectRoots) AdditionalRoots() []string { return []string{r.root} }
