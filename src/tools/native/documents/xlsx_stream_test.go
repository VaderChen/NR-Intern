package documents

import (
	"archive/zip"
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeWorkbook(t testing.TB, sharedStrings, worksheet func(*bufio.Writer)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "book.xlsx")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	archive := zip.NewWriter(file)
	text := func(content string) func(*bufio.Writer) {
		return func(w *bufio.Writer) { _, _ = w.WriteString(content) }
	}
	for _, part := range []struct {
		name  string
		write func(*bufio.Writer)
	}{
		{"xl/workbook.xml", text(`<workbook xmlns:r="r"><sheets><sheet name="製令" r:id="rId1"/></sheets></workbook>`)},
		{"xl/_rels/workbook.xml.rels", text(`<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`)},
		{"xl/sharedStrings.xml", sharedStrings},
		{"xl/worksheets/sheet1.xml", worksheet},
	} {
		output, err := archive.Create(part.name)
		if err != nil {
			t.Fatal(err)
		}
		buffered := bufio.NewWriter(output)
		part.write(buffered)
		if err := buffered.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func largeWorkbook(t testing.TB, rows int) string {
	return writeWorkbook(t, func(w *bufio.Writer) {
		fmt.Fprint(w, `<sst>`)
		for index := range rows {
			fmt.Fprintf(w, `<si><t>製令 WO-%06d</t></si>`, index+1)
		}
		fmt.Fprint(w, `</sst>`)
	}, func(w *bufio.Writer) {
		fmt.Fprintf(w, `<worksheet><dimension ref="A1:H%d"/><sheetData>`, rows)
		for index := range rows {
			fmt.Fprintf(w, `<row r="%d" spans="1:8"><c r="A%d" t="s"><v>%d</v></c>`, index+1, index+1, index)
			for _, column := range "BCDEFGH" {
				fmt.Fprintf(w, `<c r="%c%d" s="2"><v>%d</v></c>`, column, index+1, index*7)
			}
			fmt.Fprint(w, `</row>`)
		}
		fmt.Fprint(w, `</sheetData></worksheet>`)
	})
}

func readWorkbook(t testing.TB, path string, options readOptions) documentReadResult {
	t.Helper()
	result, err := readXLSX(context.Background(), path, options)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// 讀取大型工作表的一小段時，記憶體用量不隨檔案大小增加。
func TestReadLargeWorkbookUsesLittleMemory(t *testing.T) {
	path := largeWorkbook(t, 30_000)
	allocated := func(run func()) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		run()
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	used := allocated(func() {
		result := readWorkbook(t, path, readOptions{StartRow: 29_801})
		if result.Details["rows_read"] != 200 || result.Details["total_rows"] != 30_000 ||
			!strings.Contains(result.Content, "R29801: A29801=\"製令 WO-029801\" | B29801=\"208600\" |") ||
			!strings.Contains(result.Content, "R30000: A30000=\"製令 WO-030000\" |") {
			t.Fatalf("%v %.300s", result.Details, result.Content)
		}
	})
	if used > 8<<20 {
		t.Fatalf("read allocated %d bytes", used)
	}
	used = allocated(func() {
		if inspection, err := inspectXLSX(context.Background(), path, documentInspection{}); err != nil || inspection.Sections[0].Rows != 30_000 {
			t.Fatal(inspection, err)
		}
	})
	if used > 1<<20 {
		t.Fatalf("inspect allocated %d bytes", used)
	}
	// 範圍很大時，內容超過截斷位置就停止；截斷後的內容與完整讀取相同。
	full := readWorkbook(t, path, readOptions{StartRow: 1, EndRow: 30_000})
	used = allocated(func() {
		part := readWorkbook(t, path, readOptions{StartRow: 1, EndRow: 30_000, StopAfter: 20_000})
		if len(part.Content) < 20_000 || part.Content[:20_000] != full.Content[:20_000] {
			t.Fatal("truncated content differs")
		}
	})
	if used > 4<<20 {
		t.Fatalf("truncated read allocated %d bytes", used)
	}
}

// 跳過的列可能包含看起來像關閉標記的文字；略過後的列號與共用字串位置仍要正確。
func TestReadWorkbookSkipsUnusualMarkup(t *testing.T) {
	for _, prefix := range []string{"", "x:"} {
		sheet := strings.ReplaceAll(`<~worksheet xmlns:x="x"><~sheetData>
			<!-- <row r="1"> --><~row r="1"><!-- </~row> --><~c r="A1"><~v>1</~v></~c></~row>
			<~row r='2' note="a>b"><~c r="A2" t="str"><~v><![CDATA[</~row><~row r="9">]]></~v></~c></~row >
			<~row/><~row><~rowNote>x</~rowNote><?note </~row> ?></~row>
			<~row spans="1:1" r="6" long="`+strings.Repeat("長", 40_000)+`"><~c r="A6"><~v>6</~v></~c></~row>
			<~row><~c r="A7" t="s"><~v>2</~v></~c><~c r="B7" t="s"><~v>9</~v></~c></~row>
			<~row r="8"><~c r="A8"><~v>8</~v></~c></~row></~sheetData></~worksheet>`, "~", prefix)
		shared := strings.ReplaceAll(`<~sst xmlns:x="x"><~si/><~si><~t><![CDATA[</~si>]]></~t></~si><!-- <~si></~si> --><~si><~r><~t>甲</~t></~r><~r><~t>乙</~t></~r></~si></~sst>`, "~", prefix)
		path := writeWorkbook(t, func(w *bufio.Writer) { _, _ = w.WriteString(shared) }, func(w *bufio.Writer) { _, _ = w.WriteString(sheet) })
		for start, want := range map[int]string{
			1: "R1: A1=\"1\" |\nR2: A2=\"</~row><~row r=\\\"9\\\">\" |\nR6: A6=\"6\" |\nR7: A7=\"甲乙\" | B7=\"9\" |\nR8: A8=\"8\" |\n",
			5: "R6: A6=\"6\" |\nR7: A7=\"甲乙\" | B7=\"9\" |\nR8: A8=\"8\" |\n",
			7: "R7: A7=\"甲乙\" | B7=\"9\" |\nR8: A8=\"8\" |\n",
			8: "R8: A8=\"8\" |\n",
		} {
			content := readWorkbook(t, path, readOptions{StartRow: start}).Content
			if _, rows, _ := strings.Cut(content, "\n"); rows != strings.ReplaceAll(want, "~", prefix) {
				t.Errorf("prefix %q start %d: %.500q", prefix, start, rows)
			}
		}
	}
}

type repeatedRows struct {
	row    string
	offset int
}

func (r *repeatedRows) Read(buffer []byte) (int, error) {
	count := copy(buffer, r.row[r.offset:])
	r.offset = (r.offset + count) % len(r.row)
	return count, nil
}

// 跳過的列不占記憶體，不計入解析量；真正解析的內容與解壓總量都有上限。
func TestWorksheetStreamLimits(t *testing.T) {
	part := func() *limitedPart {
		opening := strings.NewReader(`<worksheet><sheetData>`)
		row := `<row><c><v>` + strings.Repeat("1", 4_000) + `</v></c></row>`
		return &limitedPart{name: "sheet", ReadCloser: io.NopCloser(io.MultiReader(opening, &repeatedRows{row: row}))}
	}
	const start = 20_000 // 前面約有 80 MB，超過一次讀完的上限。
	rows, _, _, err := extractWorksheetRows(context.Background(), part(), start, start+1, 0)
	if err != nil || len(rows) != 2 || rows[0].Number != start {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	parsing, skipping := part(), part()
	parsing.total = maxExpandedEntryBytes - 1<<20
	skipping.total, skipping.skipped = maxStreamedEntryBytes-1<<20, maxStreamedEntryBytes-1<<20
	for first, limited := range map[int]*limitedPart{1: parsing, 10_000_000: skipping} {
		if _, _, _, err := extractWorksheetRows(context.Background(), limited, first, 10_000_000, 0); err == nil || !strings.Contains(err.Error(), "expanded-size limit") {
			t.Errorf("start %d: err=%v", first, err)
		}
	}
}

// 同一段長文字被許多儲存格引用時，輸出到截斷位置就停止。
func TestReadWorkbookStopsRenderingRepeatedText(t *testing.T) {
	path := writeWorkbook(t, func(w *bufio.Writer) {
		fmt.Fprintf(w, `<sst><si><t>%s</t></si></sst>`, strings.Repeat("a", 100_000))
	}, func(w *bufio.Writer) {
		fmt.Fprint(w, `<worksheet><sheetData>`)
		for range 200 {
			fmt.Fprint(w, `<row><c t="s"><v>0</v></c></row>`)
		}
		fmt.Fprint(w, `</sheetData></worksheet>`)
	})
	if content := readWorkbook(t, path, readOptions{StartRow: 1, StopAfter: 150_000}).Content; len(content) < 150_000 || len(content) > 300_000 {
		t.Fatalf("content has %d bytes", len(content))
	}
}

func textPart(content string) *limitedPart {
	return &limitedPart{name: "part", ReadCloser: io.NopCloser(strings.NewReader(content))}
}

// 格式設定整段跳過；追蹤修訂會在 rPr 裡再放一個 rPr，不能停在內層的結尾。
func TestExtractWordParagraphsSkipsProperties(t *testing.T) {
	document := `<w:document xmlns:w="w"><w:body><w:p><w:pPr><w:pStyle w:val="Title"/><w:rPr><w:b/></w:rPr></w:pPr>
		<w:r><w:rPr><w:b/><w:rPrChange w:id="1"><w:rPr w:x="a>b"><w:i/></w:rPr></w:rPrChange><w:rPrChange><w:rPr/></w:rPrChange></w:rPr><w:t>一</w:t></w:r><w:r><w:rPr/><w:t>二</w:t></w:r>
		<w:r><!-- <w:rPr> --><w:rPr><!-- </w:rPr> --><w:sz/></w:rPr><w:t>三</w:t></w:r></w:p>
		<w:tbl><w:tblPr><w:tblW/></w:tblPr><w:tr><w:trPr/><w:tc><w:tcPr><w:tcW/></w:tcPr><w:p><w:r><w:t>四</w:t></w:r></w:p></w:tc></w:tr></w:tbl></w:body></w:document>`
	paragraphs, _, err := extractWordParagraphs(context.Background(), textPart(document), 1, 9)
	if err != nil || strings.Join(paragraphs, "|") != "[Title] 一二三|四" {
		t.Fatalf("%q %v", paragraphs, err)
	}
	if _, _, err := extractWordParagraphs(context.Background(), textPart(`<w:p><w:r><w:rPr><w:b/>`), 1, 9); err == nil {
		t.Fatal("truncated document was accepted")
	}
}

// 範圍外的段落只計數，段落編號與總數不變。
func TestExtractWordParagraphsKeepsOnlyRequestedRange(t *testing.T) {
	document := `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>一</w:t></w:r></w:p><w:p/>
		<w:tbl><w:tr><w:tc><w:p><w:r><w:t>二</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>乙</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
		<w:p><w:r><w:t>三</w:t></w:r></w:p></w:body></w:document>`
	for want, bounds := range map[string][2]int{"一|二\t乙|三": {1, 9}, "二\t乙": {2, 2}, "三": {3, 200}, "": {1, 0}} {
		paragraphs, count, err := extractWordParagraphs(context.Background(), textPart(document), bounds[0], bounds[1])
		if err != nil || count != 3 || strings.Join(paragraphs, "|") != want {
			t.Errorf("%v: %q count=%d err=%v", bounds, paragraphs, count, err)
		}
	}
}
