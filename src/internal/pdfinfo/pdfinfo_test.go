package pdfinfo

import (
	"bytes"
	"errors"
	"testing"

	"github.com/phpdave11/gofpdf"
)

func pdfFile(t *testing.T, pages int, protect func(*gofpdf.Fpdf)) []byte {
	t.Helper()
	document := gofpdf.New("P", "mm", "A4", "")
	if protect != nil {
		protect(document)
	}
	for range pages {
		document.AddPage()
		document.Rect(10, 10, 50, 50, "F")
	}
	var output bytes.Buffer
	if err := document.Output(&output); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

// 上游會拒收的檔案在保存前就要排除，否則每次都多付一次被拒收的請求。
func TestPages(t *testing.T) {
	for _, want := range []int{1, 3, 120} {
		if pages, err := Pages(pdfFile(t, want, nil)); err != nil || pages != want {
			t.Errorf("頁數 = %d，應為 %d（%v）", pages, want, err)
		}
	}
	for name, password := range map[string]string{"需要密碼": "secret", "空白密碼": ""} {
		data := pdfFile(t, 1, func(document *gofpdf.Fpdf) { document.SetProtection(gofpdf.CnProtectPrint, password, "owner") })
		if _, err := Pages(data); !errors.Is(err, ErrEncrypted) {
			t.Errorf("%s：應回報有保護，實際為 %v", name, err)
		}
	}
	whole := pdfFile(t, 2, nil)
	if _, err := Pages(bytes.ReplaceAll(whole, []byte("/Count 2"), []byte("/Count 0"))); !errors.Is(err, ErrNoPages) {
		t.Errorf("沒有頁面：%v", err)
	}
	for name, data := range map[string][]byte{
		"空白": nil, "只有開頭": []byte("%PDF-1.7\n"), "缺少結尾": whole[:len(whole)/2], "不是 PDF": []byte("純文字"), "前面有其他內容": append([]byte("x"), whole...),
		"解析套件會中止": bytes.ReplaceAll(whole, []byte("endobj"), []byte("endxxx")),
	} {
		if pages, err := Pages(data); err == nil {
			t.Errorf("%s：不應視為有效，得到 %d 頁", name, pages)
		}
	}
}

// 任意損毀都只能回傳錯誤，不能讓程式中止。
func FuzzPages(f *testing.F) {
	f.Add([]byte("%PDF-1.4\n1 0 obj\n<</Type/Catalog>>\nendobj\ntrailer<</Root 1 0 R>>\nstartxref\n9\n%%EOF"))
	f.Fuzz(func(_ *testing.T, data []byte) { _, _ = Pages(data) })
}
