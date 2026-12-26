package documents

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestWorksheetEditPreservesStyleAndOrderSmoke(t *testing.T) {
	data := []byte(`<worksheet><dimension ref="A1:C3"/><sheetData><row r="1"><c r="B1" s="4"><v>1</v></c></row><row r="3"/></sheetData></worksheet>`)
	for _, change := range []struct {
		row, column int
		value       any
	}{{1, 2, "更新"}, {1, 1, "第一欄"}, {2, 3, "新列"}, {4, 4, "擴充"}} {
		var changed int
		var err error
		data, changed, err = updateWorksheetCells(data, map[int]map[int]worksheetCellValue{change.row: {change.column: {Value: change.value}}})
		if err != nil || changed != 1 {
			t.Fatal("更新未成功", err)
		}
	}
	text := string(data)
	if !strings.Contains(text, `<c r="B1" t="inlineStr" s="4"`) || !strings.Contains(text, `<dimension ref="A1:D4"/>`) {
		t.Fatalf("樣式或維度未保留：%s", text)
	}
	if strings.Index(text, `r="A1"`) > strings.Index(text, `r="B1"`) || strings.Index(text, `<row r="2"`) > strings.Index(text, `<row r="3"`) {
		t.Fatal("儲存格或列順序改變")
	}
	data, changed, err := updateWorksheetCells(data, map[int]map[int]worksheetCellValue{1: {2: {}}})
	if err != nil || changed != 1 || bytes.Contains(data, []byte(`r="B1"`)) {
		t.Fatal("清除儲存格未成功", err)
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	for {
		_, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal("產出的 XML 無法解碼", err)
		}
	}
}
