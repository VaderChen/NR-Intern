package documents

import (
	"bytes"
	"strings"
	"testing"
)

// 工作表逐列寫出：空列不輸出、公式可以在資料範圍之外、文字照 XML 規則處理。
func TestWriteWorksheet(t *testing.T) {
	render := func(sheet spreadsheetSheet) string {
		prepared, err := prepareWorksheet(sheet)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if err := prepared.write(&output); err != nil {
			t.Fatal(err)
		}
		return output.String()
	}
	got := render(spreadsheetSheet{
		HeaderRows: 1, AutoFilter: true, FreezeRows: 1, ColumnWidths: map[string]float64{"b": 12.5},
		Rows: [][]any{
			{"名<稱", "a<b>&\"'"}, {}, {nil, nil}, {1.5, float32(0.25), 7, int64(-8), true, nil, false},
			{"tab\t\n\r", "\x01控制\uFFFE字元", "\xff", []any{1.0, "x"}, ""},
		},
		Formulas: map[string]string{"A4": "=SUM(B4:C4)", "E5": " =A5 & \"<\" ", "aa4": "=1", "B7": "=A1", "C7": "="},
	})
	want := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><dimension ref="A1:AA7"/>` +
		`<cols><col min="2" max="2" width="12.5" customWidth="1"/></cols>` +
		`<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews><sheetFormatPr defaultRowHeight="15"/><sheetData>` +
		`<row r="1"><c r="A1" t="inlineStr" s="1"><is><t xml:space="preserve">名&lt;稱</t></is></c><c r="B1" t="inlineStr" s="1"><is><t xml:space="preserve">a&lt;b&gt;&amp;&#34;&#39;</t></is></c></row>` +
		`<row r="4"><c r="A4"><f>SUM(B4:C4)</f><v>1.5</v></c><c r="B4"><v>0.25</v></c><c r="C4"><v>7</v></c><c r="D4"><v>-8</v></c><c r="E4" t="b"><v>1</v></c><c r="G4" t="b"><v>0</v></c><c r="AA4"><f>1</f></c></row>` +
		`<row r="5"><c r="A5" t="inlineStr"><is><t xml:space="preserve">tab&#x9;&#xA;&#xD;</t></is></c><c r="B5" t="inlineStr"><is><t xml:space="preserve">控制字元</t></is></c><c r="C5" t="inlineStr"><is><t xml:space="preserve">` + "\uFFFD" + `</t></is></c>` +
		`<c r="D5" t="inlineStr"><is><t xml:space="preserve">[1 x]</t></is></c><c r="E5" t="str"><f>A5 &amp; &#34;&lt;&#34;</f><v></v></c></row>` +
		`<row r="7"><c r="B7"><f>A1</f></c><c r="C7"></c></row>` +
		`</sheetData><autoFilter ref="A1:AA7"/><pageMargins left="0.7" right="0.7" top="0.75" bottom="0.75" header="0.3" footer="0.3"/></worksheet>`
	if got != want {
		t.Errorf("工作表內容不同：\n得到 %s\n應為 %s", got, want)
	}
	if empty := render(spreadsheetSheet{AutoFilter: true, Rows: [][]any{{nil}}}); !strings.Contains(empty, `<dimension ref="A1"/>`) || !strings.Contains(empty, `<sheetData></sheetData><pageMargins`) {
		t.Errorf("空白工作表：%s", empty)
	}
	for name, sheet := range map[string]spreadsheetSheet{
		"公式位置": {Formulas: map[string]string{"第一格": "=1"}}, "欄名": {ColumnWidths: map[string]float64{"1": 10}},
		"欄寬": {ColumnWidths: map[string]float64{"A": 300}}, "凍結列數": {FreezeRows: 1_048_576}, "欄數": {Rows: [][]any{make([]any, 16_385)}},
	} {
		if _, err := prepareWorksheet(sheet); err == nil {
			t.Errorf("%s不正確時應在寫檔前回報", name)
		}
	}
}
