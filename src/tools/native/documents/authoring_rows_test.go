package documents

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 標題與段落夾帶的 rows：內容已在 text 就忽略，有 text 沒有的內容則在寫檔前回報。
func TestCreateHandlesRowsOutsideTables(t *testing.T) {
	block := func(kind, text string, rows any) map[string]any {
		return map[string]any{"type": kind, "text": text, "level": 1, "rows": rows}
	}
	root := t.TempDir()
	first := block("heading", "產線狀況", []any{map[string]any{"text": "產線狀況"}})
	result := createText(t, root, map[string]any{"path": "ok.md", "blocks": []any{
		first,
		block("paragraph", "共 264 筆，良率 98.5。", []any{"共 264 筆", []any{264, 98.5, nil}}),
		block("bullet", "沒有內容的 rows", []any{}),
		block("table", "", []any{[]any{"批號", "數量"}, []any{"A-001", "264"}}),
	}})
	if result.IsError {
		t.Fatalf("用不到的 rows 讓文件建立失敗：%s", result.Content)
	}
	data, err := os.ReadFile(filepath.Join(root, "ok.md"))
	if err != nil || !strings.Contains(string(data), "產線狀況") || !strings.Contains(string(data), "A-001") {
		t.Fatalf("%v %s", err, data)
	}
	if _, kept := first["rows"]; !kept {
		t.Fatal("改動了呼叫端的參數")
	}

	for name, rows := range map[string]any{
		"物件": []any{map[string]any{"text": "只在 rows 的說明"}}, "格式正確": []any{[]any{"只在 rows 的說明"}},
	} {
		result = createText(t, root, map[string]any{"path": "lost.md", "blocks": []any{
			map[string]any{"type": "paragraph", "text": "前言"}, block("paragraph", "產線狀況", rows),
		}})
		if !result.IsError || !strings.Contains(result.Content, "blocks[1]") || !strings.Contains(result.Content, "paragraph") {
			t.Fatalf("%s：內容被丟掉卻沒有回報：%+v", name, result)
		}
		if _, err := os.Stat(filepath.Join(root, "lost.md")); !os.IsNotExist(err) {
			t.Fatalf("%s：回報錯誤卻已寫檔", name)
		}
	}
}

// 每筆一列、以 | 分欄的寫法依序成列；欄數不一致或混用位置時照常回報，不猜測。
func TestDelimitedUpdatesBecomeRows(t *testing.T) {
	update := func(sheet, value string) cellUpdate { return cellUpdate{Sheet: sheet, Value: value} }
	sheets, err := sheetsFromCellUpdates([]cellUpdate{
		update("明細", "2026 年產線明細"), update("明細", "批號 | 數量 | 狀態"), update("統計", "| 部門 | 數量 |"), update("統計", "|---|:--:|"),
		update("明細", "A-001 | 264 | 完成"), update("統計", "| 組裝, 包裝 | 12 |"), update("明細", "A-002 | | 等待"),
	})
	if err != nil || len(sheets) != 2 {
		t.Fatalf("%v %+v", err, sheets)
	}
	want := map[string]string{
		"明細": "[[2026 年產線明細] [批號 數量 狀態] [A-001 264 完成] [A-002  等待]]",
		"統計": "[[部門 數量] [組裝, 包裝 12]]",
	}
	for _, sheet := range sheets {
		if got := strings.ReplaceAll(fmt.Sprint(sheet.Rows), " <nil>", ""); got != want[sheet.Name] {
			t.Errorf("%s = %s，應為 %s", sheet.Name, got, want[sheet.Name])
		}
	}
	for name, updates := range map[string][]cellUpdate{
		"欄數不一致": {update("S", "a | b"), update("S", "a | b | c")},
		"混用位置":  {{Sheet: "S", Cell: "A1", Value: "標題"}, update("S", "a | b")},
		"沒有分欄":  {update("S", "甲"), update("S", "乙")},
	} {
		if sheets, err := sheetsFromCellUpdates(updates); err == nil {
			t.Errorf("%s：不該猜測位置：%+v", name, sheets)
		}
	}
}
