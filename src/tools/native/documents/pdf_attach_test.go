package documents

import (
	"AgenticService/src/internal/pdfinfo"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/phpdave11/gofpdf"
)

func writeScannedPDF(t *testing.T, path string, pages int, protect bool) []byte {
	t.Helper()
	document := gofpdf.New("P", "mm", "A4", "")
	if protect {
		document.SetProtection(gofpdf.CnProtectPrint, "", "owner")
	}
	for range pages {
		document.AddPage()
		document.Rect(10, 10, 50, 50, "F")
	}
	if err := document.OutputFileAndClose(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// 沒有文字層時只提供選取的頁面；為了一頁附上整份檔案，之後每一步都要多付那些頁面的費用。
func TestDocumentReadOffersPagesWithoutText(t *testing.T) {
	root := t.TempDir()
	whole := writeScannedPDF(t, filepath.Join(root, "掃描.pdf"), 12, false)
	writeMinimalPDF(t, filepath.Join(root, "text.pdf"), "Hello PDF")
	read := func(arguments map[string]any) (string, func(int64) ([]byte, string, error)) {
		t.Helper()
		result := executeDocumentTool(t, NewReadTool(2*1024*1024, 64*1024), root, "document_read", arguments)
		if result.IsError {
			t.Fatal(result.Content)
		}
		return result.DocumentName, result.Document
	}
	if name, open := read(map[string]any{"path": "text.pdf"}); open != nil || name != "" {
		t.Error("有文字的 PDF 不需要附上畫面")
	}
	name, open := read(map[string]any{"path": "掃描.pdf", "end_page": 99})
	if data, source, err := open(1 << 20); err != nil || source != "" || name != "掃描.pdf" || !bytes.Equal(data, whole) {
		t.Errorf("整份讀取時應附上原檔：%q，%d bytes（%v）", name, len(data), err)
	}
	if _, _, err := open(int64(len(whole)) - 1); err == nil {
		t.Error("超過上限的檔案不應附上")
	}
	name, open = read(map[string]any{"path": "掃描.pdf", "start_page": 3, "end_page": 4})
	data, source, err := open(1 << 20)
	if err != nil || name != "掃描-第3-4頁.pdf" {
		t.Fatalf("%q %v", name, err)
	}
	if pages, err := pdfinfo.Pages(data); err != nil || pages != 2 {
		t.Errorf("附上 %d 頁，應為 2 頁（%v）", pages, err)
	}
	_, again, _ := open(1 << 20)
	_, open = read(map[string]any{"path": "掃描.pdf", "start_page": 4, "end_page": 4})
	if _, other, err := open(1 << 20); err != nil || source == "" || again != source || other == source {
		t.Errorf("來源應能分辨相同與不同的頁面：%q %q %q（%v）", source, again, other, err)
	}
	name, open = read(map[string]any{"path": "掃描.pdf", "end_page": 2})
	if data, _, err := open(1 << 20); err != nil || name != "掃描-第1-2頁.pdf" || bytes.Equal(data, whole) {
		t.Errorf("從第一頁開始的部分頁面不應附上整份：%q（%v）", name, err)
	}
	if _, _, err := open(10); err == nil {
		t.Error("選取的頁面超過上限時不應附上")
	}
	if err := os.Remove(filepath.Join(root, "掃描.pdf")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := open(1 << 20); err == nil {
		t.Error("檔案已不存在時應回報錯誤")
	}
}
