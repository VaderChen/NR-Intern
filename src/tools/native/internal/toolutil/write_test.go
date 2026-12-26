package toolutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// strings.EqualFold 視為相同的名稱，折疊後必須相同；不同的不能混在一起，否則沙箱的排除檢查會不準。
func TestFoldPathMatchesEqualFold(t *testing.T) {
	for _, pair := range [][2]string{{"FastChIME", "FastCHIME"}, {"straße", "STRAẞE"}, {"Kelvin", "\u212Aelvin"}, {"ſ", "S"}, {"Σίσυφος", "ΣΊΣΥΦΟΣ"}, {"製令", "製令"}, {"a", "b"}, {"İ", "i"}, {"@", "`"}, {"[", "{"}} {
		if got, want := foldPath(pair[0]) == foldPath(pair[1]), strings.EqualFold(pair[0], pair[1]); got != want {
			t.Errorf("%q 與 %q 折疊後相同=%v，應為 %v", pair[0], pair[1], got, want)
		}
	}
	for character := rune(1); character < 0x1FFFF; character++ {
		if next := unicode.SimpleFold(character); foldPath(string(character)) != foldPath(string(next)) {
			t.Fatalf("%U 與 %U 折疊後不同", character, next)
		}
	}
}

// 同一個檔案以不同大小寫或經由連結寫入時必須排隊；尚未建立的檔案也一樣。
func TestFileWriteLockIsSharedByAliases(t *testing.T) {
	base := t.TempDir()
	folder := filepath.Join(base, "Project")
	if err := os.Mkdir(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Skip("無法建立連結：", err)
	}
	want := fileWriteLock(filepath.Join(folder, "Report.md"))
	for _, alias := range []string{filepath.Join(folder, "REPORT.md"), filepath.Join(link, "report.md"), filepath.Join(folder, "sub", "..", "Report.md")} {
		if fileWriteLock(alias) != want {
			t.Errorf("%s 沒有使用同一個鎖", alias)
		}
	}
}

// 寫檔不應隨目錄中的檔案數量變慢。
func BenchmarkFileWriteLockInLargeDirectory(b *testing.B) {
	directory := b.TempDir()
	for index := range 5000 {
		if err := os.WriteFile(filepath.Join(directory, fmt.Sprintf("file-%d", index)), nil, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	path := filepath.Join(directory, "target.txt")
	b.ReportAllocs()
	for b.Loop() {
		if fileWriteLock(path) == nil {
			b.Fatal("沒有鎖")
		}
	}
}

// 保存原本內容的函式必須在取代之前呼叫一次；沒有寫入時不可呼叫。
func TestBeforeWriteSeesThePreviousContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	var seen []string
	before := func(target string, next []byte) {
		previous, err := os.ReadFile(target)
		if err != nil {
			previous = []byte("（不存在）")
		}
		seen = append(seen, string(previous)+"→"+string(next))
	}
	for _, step := range []struct {
		content   string
		overwrite bool
	}{{"一", false}, {"二", false}, {"三", true}} {
		_ = AtomicWriteFile(path, []byte(step.content), 0o640, step.overwrite, before)
	}
	_, _, _ = AtomicUpdateFile(path, 1024, before, func([]byte) ([]byte, error) { return []byte("四"), nil })
	_, _, _ = AtomicUpdateFile(path, 1024, before, func([]byte) ([]byte, error) { return nil, fmt.Errorf("不符") })
	_ = AtomicWriteFile(filepath.Join(path, "missing"), []byte("五"), 0o640, true, before)
	if got := strings.Join(seen, " "); got != "（不存在）→一 一→三 三→四" {
		t.Errorf("呼叫紀錄：%s", got)
	}
}
