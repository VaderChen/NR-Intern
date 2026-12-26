package documents

import (
	"fmt"
	"strings"
	"testing"
)

// 一次更新散布在整張工作表的 200 格；成本應取決於工作表大小，不隨更新數量倍增。
func BenchmarkFunctionWorksheetUpdate(b *testing.B) {
	var sheet strings.Builder
	sheet.WriteString(`<worksheet><sheetData>`)
	cells := map[int]map[int]worksheetCellValue{}
	for row := 1; row <= 5000; row++ {
		fmt.Fprintf(&sheet, `<row r="%d"><c r="A%d"><v>1</v></c><c r="B%d" s="2"/><c r="C%d"><v>3</v></c></row>`, row, row, row, row)
		if row%25 == 0 {
			cells[row] = map[int]worksheetCellValue{2: {Value: "完成"}}
		}
	}
	sheet.WriteString(`</sheetData></worksheet>`)
	data := []byte(sheet.String())
	b.ReportAllocs()
	for b.Loop() {
		if _, changed, err := updateWorksheetCells(data, cells); err != nil || changed != 200 {
			b.Fatal("更新儲存格失敗", changed, err)
		}
	}
}
