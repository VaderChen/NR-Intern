package files

import (
	"bufio"
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// referenceSearch 是逐行讀取檔案的直接寫法，作為 lineSearch 的對照。
func referenceSearch(t *testing.T, path string, matcher func([]byte) int, remaining int) ([]SearchMatch, error) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var matches []SearchMatch
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, maxLineBytes)
	for number := 1; scanner.Scan(); number++ {
		line := scanner.Bytes()
		if bytes.IndexByte(line, 0) >= 0 {
			return nil, nil
		}
		if column := matcher(line); column >= 0 {
			matches = append(matches, SearchMatch{Path: "檔案", Line: number, Column: column + 1, Preview: previewLine(line, column)})
			if len(matches) >= remaining {
				break
			}
		}
	}
	return matches, scanner.Err()
}

// 一次讀完整份檔案只是為了省時間；行號、欄位、行尾處理、二進位檔與筆數上限都要與逐行讀取相同。
func TestLineSearchMatchesReference(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	pieces := []string{"\n", "\n", "\r\n", "\r", " ", "Order", "order-1", "製令", "K", "É", "x", "\xff", "^", strings.Repeat("填", 50)}
	directory := t.TempDir()
	contents := []string{
		"", "\n", "\r", "\r\n", "order", "order\r", "order\r\n", "order\n\x00", "\x00\norder", "order\nx\x00\norder",
		strings.Repeat("無關\n", 70_000) + "order", strings.Repeat("x", wholeFileBytes-6) + "\norder", strings.Repeat("x", wholeFileBytes-5) + "\norder",
		"order\n" + strings.Repeat("x", maxLineBytes-1) + "\norder", "order\n" + strings.Repeat("x", maxLineBytes) + "\norder",
	}
	for range 600 {
		var content strings.Builder
		for range random.IntN(40) {
			piece := pieces[random.IntN(len(pieces))]
			if random.IntN(200) == 0 {
				piece = "\x00"
			}
			content.WriteString(piece)
		}
		contents = append(contents, content.String())
	}
	queries := []struct{ query, mode string }{{"ORDER", "text"}, {"k", "text"}, {"製令", "text"}, {"é", "text"}, {"order\n", "text"}, {"order$", "regex"}, {"^$", "regex"}, {"^x", "regex"}, {`\Aorder`, "regex"}, {`r[^a]`, "regex"}}
	type key struct {
		index     int
		sensitive bool
	}
	searches, found := map[key]*lineSearch{}, 0
	for number, content := range contents {
		path := filepath.Join(directory, fmt.Sprint(number))
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		for index, query := range queries {
			for _, sensitive := range []bool{false, true} {
				matcher, err := buildMatcher(query.query, query.mode, sensitive)
				if err != nil {
					t.Fatal(err)
				}
				// 每種查詢共用同一份狀態，與實際搜尋多個檔案時相同。
				search := searches[key{index, sensitive}]
				if search == nil {
					search = &lineSearch{matcher: matcher, wholeText: query.mode == "text", yielded: time.Now()}
					searches[key{index, sensitive}] = search
				}
				remaining := []int{1, 2, 500}[random.IntN(3)]
				want, wantErr := referenceSearch(t, path, matcher, remaining)
				file, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				got, gotErr := search.file(t.Context(), file, int64(len(content)), "檔案", remaining)
				_ = file.Close()
				if (gotErr != nil) != (wantErr != nil) || gotErr == nil && len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
					t.Fatalf("內容 %.80q 查詢 %+v 區分大小寫 %v 上限 %d：\n得到 %+v %v\n應為 %+v %v", content, query, sensitive, remaining, got, gotErr, want, wantErr)
				}
				found += len(got)
			}
		}
	}
	if found < 1_000 {
		t.Errorf("只比對到 %d 筆結果，測試資料沒有涵蓋到", found)
	}
}

// 略過的檔案數與各種上限的說明，不能因為改變查詢檔案狀態的時機而不同。
func TestSearchCountsSkippedAndOversizedFiles(t *testing.T) {
	root := t.TempDir()
	write := func(name string, size int, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), bytes.Repeat([]byte("x"), size), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", 10, 0o600)
	write("b.txt", 10, 0o600)
	write("c-large.txt", 101, 0o600)
	write("d-locked.txt", 10, 0)
	write("e-locked-large.txt", 101, 0)
	if file, err := os.Open(filepath.Join(root, "d-locked.txt")); err == nil {
		_ = file.Close()
		t.Skip("此環境不受檔案權限限制")
	}
	for _, test := range []struct {
		files, scanned, skipped int
		incomplete              bool
	}{{100, 3, 3, false}, {3, 3, 3, false}, {2, 2, 1, true}, {1, 1, 0, true}} {
		result := searchContent(t, NewSearchTool(100, test.files), root, map[string]any{"query": "找不到"})
		if result.Details["files_scanned"] != test.scanned || result.Details["files_skipped"] != test.skipped || result.Details["truncated"] != test.incomplete {
			t.Errorf("上限 %d 個檔案：%v", test.files, result.Details)
		}
	}
	if result := searchContent(t, NewSearchTool(100, 100), root, map[string]any{"query": "LARGE", "mode": "filename"}); result.Details["match_count"] != 2 || result.Details["files_scanned"] != 5 {
		t.Errorf("檔名搜尋：%v", result.Details)
	}
}

// ^ 與 $ 以行為單位；整份內容先行比對的捷徑不適用於正規表示式。
func TestSearchAnchorsRegexToLines(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("第一行\r\norder\r\n第三行"), 0o600); err != nil {
		t.Fatal(err)
	}
	if result := searchContent(t, NewSearchTool(0, 0), root, map[string]any{"query": "^ORDER$", "mode": "regex"}); !strings.Contains(result.Content, "2:1: order") {
		t.Error(result.Content)
	}
}
