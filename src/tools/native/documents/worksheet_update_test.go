package documents

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"testing"
)

// worksheetGrid 以一般 XML 解析器讀出各儲存格，順便確認順序遞增、沒有重複、前綴一致。
func worksheetGrid(t *testing.T, data []byte) map[string]string {
	t.Helper()
	grid := map[string]string{}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	row, column := 0, 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return grid
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, data)
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		if start.Name.Space != "ns" {
			t.Fatalf("<%s> 不在工作表的命名空間\n%s", start.Name.Local, data)
		}
		switch start.Name.Local {
		case "row":
			next := row + 1
			if value := xmlAttribute(start, "r"); value != "" {
				fmt.Sscan(value, &next)
			}
			if next <= row {
				t.Fatalf("列順序錯誤\n%s", data)
			}
			row, column = next, 0
		case "c":
			next := column + 1
			if reference := xmlAttribute(start, "r"); reference != "" {
				var inRow int
				if inRow, next = cellCoordinate(reference); inRow != row {
					t.Fatalf("%s 寫到第 %d 列\n%s", reference, row, data)
				}
			}
			if next <= column {
				t.Fatalf("欄順序錯誤\n%s", data)
			}
			column = next
			var cell struct {
				Formula string `xml:"f"`
				Value   string `xml:"v"`
				Text    string `xml:"is>t"`
			}
			if err := decoder.DecodeElement(&cell, &start); err != nil {
				t.Fatalf("%v\n%s", err, data)
			}
			grid[fmt.Sprintf("%d,%d", row, column)] = fmt.Sprintf("%s|%s|%s", xmlAttribute(start, "s"), cell.Formula, cell.Value+cell.Text)
		}
	}
}

// 隨機工作表含自我結束的列與儲存格、省略的座標、命名空間前綴；更新後只有指定的儲存格改變。
func TestUpdateWorksheetCellsChangesOnlyTheGivenCells(t *testing.T) {
	for seed := int64(0); seed < 3000; seed++ {
		random := rand.New(rand.NewSource(seed))
		p := []string{"", "x:"}[random.Intn(2)]
		var sheet strings.Builder
		fmt.Fprintf(&sheet, `<%sworksheet xmlns%s="ns"><%sdimension ref="A1:C3"/><%scols><%scol min="1" max="1"/></%scols>`, p, map[string]string{"": "", "x:": ":x"}[p], p, p, p, p)
		if random.Intn(12) == 0 {
			fmt.Fprintf(&sheet, `<%ssheetData/>`, p)
		} else {
			fmt.Fprintf(&sheet, `<%ssheetData>`, p)
			for row, last := 1+random.Intn(3), 0; row < 12; row += 1 + random.Intn(3) {
				reference := fmt.Sprintf(` r="%d"`, row)
				if row == last+1 && random.Intn(3) == 0 {
					reference = ""
				}
				last = row
				if random.Intn(4) == 0 {
					fmt.Fprintf(&sheet, `<%srow%s ht="20" />`, p, reference)
					continue
				}
				fmt.Fprintf(&sheet, `<%srow%s>`, p, reference)
				for column, previous := 1+random.Intn(3), 0; column < 9; column += 1 + random.Intn(3) {
					reference := fmt.Sprintf(` r="%s%d"`, spreadsheetColumnName(column), row)
					if column == previous+1 && random.Intn(3) == 0 {
						reference = ""
					}
					previous = column
					switch random.Intn(4) {
					case 0:
						fmt.Fprintf(&sheet, `<%sc%s s="%d"/>`, p, reference, 1+random.Intn(5))
					case 1:
						fmt.Fprintf(&sheet, `<%sc%s t="inlineStr"><%sis><%st>a&lt;/c&gt;%d</%st></%sis></%sc>`, p, reference, p, p, random.Intn(9), p, p, p)
					case 2:
						fmt.Fprintf(&sheet, `<%sc%s s="7"><%sf>A1&amp;"&gt;"</%sf><%sv>%d</%sv></%sc >`, p, reference, p, p, p, random.Intn(9), p, p)
					default:
						fmt.Fprintf(&sheet, `<%sc%s><!-- </c> --><%sv>%d</%sv></%sc>`, p, reference, p, random.Intn(9), p, p)
					}
				}
				fmt.Fprintf(&sheet, `</%srow>`, p)
			}
			fmt.Fprintf(&sheet, `</%ssheetData>`, p)
		}
		fmt.Fprintf(&sheet, `<%spageMargins left="0.7"/></%sworksheet>`, p, p)
		source := []byte(sheet.String())
		if strings.Contains(sheet.String(), "<!--") && p == "" {
			// 註解裡的結尾標記只在有前綴時不會混淆；沒有前綴的檔案不含這種寫法。
			source = bytes.ReplaceAll(source, []byte("<!-- </c> -->"), nil)
		}
		want := worksheetGrid(t, source)
		cells, changed := map[int]map[int]worksheetCellValue{}, 0
		for count := random.Intn(12); count > 0; count-- {
			row, column := 1+random.Intn(14), 1+random.Intn(11)
			if _, exists := cells[row][column]; exists {
				continue
			}
			if cells[row] == nil {
				cells[row] = map[int]worksheetCellValue{}
			}
			key := fmt.Sprintf("%d,%d", row, column)
			style := strings.SplitN(want[key], "|", 2)[0]
			_, exists := want[key]
			switch random.Intn(4) {
			case 0:
				cells[row][column] = worksheetCellValue{}
				if delete(want, key); exists {
					changed++
				}
				continue
			case 1:
				cells[row][column] = worksheetCellValue{Value: 1.5, Formula: `A1&"</c>"`}
				want[key] = style + `|A1&"</c>"|1.5`
			default:
				cells[row][column] = worksheetCellValue{Value: "<新>&"}
				want[key] = style + "||<新>&"
			}
			changed++
		}
		updated, count, err := updateWorksheetCells(source, cells)
		if err != nil || count != changed {
			t.Fatalf("seed %d：改變 %d 格，應為 %d；%v\n%s", seed, count, changed, err, source)
		}
		if got := worksheetGrid(t, updated); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("seed %d：\n原本 %s\n更新 %v\n結果 %s\n得到 %v\n應為 %v", seed, source, cells, updated, got, want)
		}
		if changed == 0 && !bytes.Equal(updated, source) && !bytes.Contains(source, []byte("sheetData/>")) {
			t.Fatalf("seed %d：沒有改變卻改寫內容\n%s\n%s", seed, source, updated)
		}
	}
	for _, malformed := range []string{
		`<worksheet/>`, `<worksheet><sheetData>`, `<worksheet><sheetData><row r="1"></sheetData></worksheet>`,
		`<worksheet><sheetData><row r="2"/><row r="1"/></sheetData></worksheet>`,
		`<worksheet><sheetData><row r="1"><c r="B1"/><c r="A1"/></row></sheetData></worksheet>`,
	} {
		if _, _, err := updateWorksheetCells([]byte(malformed), map[int]map[int]worksheetCellValue{1: {3: {Value: 1}}}); err == nil {
			t.Errorf("損壞的工作表應回報錯誤：%s", malformed)
		}
	}
}

// 沒有文字的 <w:t/> 不能把後面的標記當成自己的內容一起取代。
func TestReplaceTextSkipsSelfClosingElements(t *testing.T) {
	source := `<w:p w:id="1"/><w:p w:id="2"><w:r><w:t xml:space="preserve"/></w:r><w:r><w:t>舊值</w:t></w:r></w:p>`
	updated, count := replaceXMLGroupedText([]byte(source), wordParagraphXMLPattern, "舊值", "新值", -1)
	if want := strings.Replace(source, "舊值", "新值", 1); count != 1 || string(updated) != want {
		t.Fatalf("取代 %d 處：%s", count, updated)
	}
}

// 略過解析只是省下時間；各種寫法的錯誤值與 #REF! 都要照常回報。
func TestScanWorksheetErrorsFindsEveryNotation(t *testing.T) {
	for cell, want := range map[string]string{
		`<c r="A1"><v>1</v></c>`:                               "",
		`<c r="A1" t="str"><v>e</v></c>`:                       "",
		`<c r="A1" t="e"><v>#DIV/0!</v></c>`:                   "xlsx_cached_formula_error",
		`<c r="A1" t='e'><v>N/A</v></c>`:                       "xlsx_cached_formula_error",
		`<c r="A1" t="&#101;"><v>N/A</v></c>`:                  "xlsx_cached_formula_error",
		`<c r="A1"><f>SUM(#ref!)</f></c>`:                      "xlsx_formula_ref_error",
		`<c r="A1"><f>SUM(&#x23;REF!)</f></c>`:                 "xlsx_formula_ref_error",
		`<c r="A1"><f>1+1</f><v>2</v></c><c r="B1" t="n"></c>`: "",
	} {
		collector := &validationCollector{}
		scanWorksheetErrors(t.Context(), []byte(`<worksheet><sheetData><row r="1">`+cell+`</row></sheetData></worksheet>`), "sheet1.xml", collector)
		got := ""
		for _, issue := range collector.issues {
			got += issue.Code
		}
		if got != want {
			t.Errorf("%s 回報 %q，應為 %q", cell, got, want)
		}
	}
}
