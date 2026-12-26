package documents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePDF(t *testing.T, objects ...string) string {
	t.Helper()
	var output strings.Builder
	output.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for index, object := range objects {
		offsets[index] = output.Len()
		fmt.Fprintf(&output, "%d 0 obj\n%s\nendobj\n", index+1, object)
	}
	table := output.Len()
	fmt.Fprintf(&output, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&output, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&output, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, table)
	path := filepath.Join(t.TempDir(), "sample.pdf")
	if err := os.WriteFile(path, []byte(output.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pdfStream(content string) string {
	return fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content)
}

func pdfCharacterMap(code, unicode string) string {
	return pdfStream("/CIDInit /ProcSet findresource begin 12 dict begin begincmap 1 begincodespacerange <0000> <FFFF> endcodespacerange " +
		"1 beginbfchar <" + code + "> <" + unicode + "> endbfchar endcmap end end")
}

// 合併過的 PDF 常以同一個名稱代表不同字型；每一頁都要使用自己的字型解讀文字。
func TestReadPDFUsesFontsOfEachPage(t *testing.T) {
	path := writePDF(t,
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 5 0 R /Resources << /Font << /F1 7 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 6 0 R /Resources << /Font << /F1 8 0 R >> >> >>",
		pdfStream("BT /F1 12 Tf 14 TL <0001> Tj T* [<0001> -20 <0001>] TJ ET"),
		pdfStream("BT /F1 12 Tf 14 TL <0001> Tj <0001> ' 1 2 <0001> \" /F9 12 Tf (raw) Tj ET"),
		"<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /ToUnicode 9 0 R >>",
		"<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /ToUnicode 10 0 R >>",
		pdfCharacterMap("0001", "7532"), pdfCharacterMap("0001", "4E59"),
	)
	if first, err := readPDF(context.Background(), path, readOptions{StartPage: 1, EndPage: 2, StopAfter: 5}); err != nil || strings.Contains(first.Content, "[Page 2/2]") {
		t.Fatalf("超過截斷位置仍繼續讀取：%q %v", first.Content, err)
	}
	result, err := readPDF(context.Background(), path, readOptions{StartPage: 1, EndPage: 2})
	if err != nil || result.Content != "[Page 1/2]\n甲\n甲甲\n\n[Page 2/2]\n乙\n乙\n乙raw\n" {
		t.Fatalf("%q %v", result.Content, err)
	}
}

// 頁面內容可以放在表單物件中，並使用表單自己的字型；互相引用的表單不能造成無限遞迴。
func TestReadPDFFollowsForms(t *testing.T) {
	form := func(resources, content string) string {
		return fmt.Sprintf("<< /Type /XObject /Subtype /Form %s /Length %d >>\nstream\n%s\nendstream", resources, len(content), content)
	}
	path := writePDF(t,
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 7 0 R >> /XObject << /X1 5 0 R /X2 6 0 R >> >> >>",
		pdfStream("/X1 Do BT /F1 12 Tf <0001> Tj ET /X2 Do"),
		form("/Matrix [1 0 0 1 0 40] /Resources << /Font << /F1 8 0 R >> >>", "BT /F1 12 Tf <0001> Tj ET"),
		form("", "BT /F1 12 Tf <0001> Tj ET /X2 Do /X2 Do"),
		"<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /ToUnicode 9 0 R >>",
		"<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /ToUnicode 10 0 R >>",
		pdfCharacterMap("0001", "7532"), pdfCharacterMap("0001", "4E59"),
	)
	result, err := readPDF(context.Background(), path, readOptions{StartPage: 1})
	if err != nil || !strings.HasPrefix(result.Content, "[Page 1/1]\n乙\n甲甲") || strings.Count(result.Content, "甲") > 1<<maxPDFFormDepth {
		t.Fatalf("%.200q %v", result.Content, err)
	}
}

func TestCharacterMapDecoding(t *testing.T) {
	mapped := readCharacterMapText(`/CIDInit /ProcSet findresource begin % <0000>
		<< /Registry (Adobe) >> def 2 begincodespacerange <00> <7F> <8000> <FFFF> endcodespacerange
		2 beginbfchar <41> <0041> <8001><D83D DE00> endbfchar
		3 beginbfrange <8A00> <8CFF> <8A00> <9000> <9002> [<7532> <4E59>] <42><44><0061> endbfrange endcmap`)
	for raw, want := range map[string]string{
		"A":                        "A",
		"\x80\x01":                 "😀",
		"\x8a\x2d\x8b\x49":         "設證", // 範圍跨過 256 個字，高位元組也要遞增。
		"\x90\x00\x90\x01\x90\x02": "甲乙\uFFFD",
		"BD":                       "ac",
		"\x7f\x80":                 "\uFFFD\uFFFD",
	} {
		if got := mapped.Decode(raw); got != want {
			t.Errorf("%x: %q, want %q", raw, got, want)
		}
	}
	if got := normalizePDFText("使⽤⿕ ofﬁce ⿰"); got != "使用龠 office ⿰" {
		t.Errorf("normalized = %q", got)
	}
	if readCharacterMapText("/CIDInit begincmap endcmap") != nil {
		t.Error("empty map should be ignored")
	}
}

// 換行與空白依文字位置決定；逐字定位的 PDF 不能變成一個字一行。
func TestReadPDFUsesTextPositions(t *testing.T) {
	path := writePDF(t,
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 5 0 R /F2 6 0 R >> >> >>",
		pdfStream(strings.Join([]string{
			// Helvetica 的 H 寬 722、i 寬 222：逐字定位仍是同一個字。
			"BT /F1 10 Tf 1 0 0 1 100 700 Tm (H) Tj ET BT /F1 10 Tf 1 0 0 1 107.22 700 Tm (i) Tj ET",
			"BT /F1 10 Tf 1 0 0 1 112.5 700 Tm (all) Tj 1 0 0 1 300 700 Tm (A-1) Tj ET",
			"BT /F1 10 Tf 12 TL 100 680 Td [(wo) -20 (rd) -300 (two)] TJ T* (next) Tj ( ) Tj 0 -12 Td (last) Tj ET",
			// 上標不換行；縮放後的座標以實際字級判斷。
			"q 2 0 0 2 0 0 cm BT /F1 5 Tf 1 0 0 1 50 300 Tm (m) Tj /F1 3 Tf 1 0 0 1 54.3 301.5 Tm (2) Tj ET Q",
			// 中文字距較大仍是連續文字；未附寬度時使用預設的全形寬度。
			"BT /F2 10 Tf 1 0 0 1 100 500 Tm [<8A2D> -200 <5099>] TJ 1 0 0 1 128 500 Tm <72C0> Tj ET",
			// 座標轉換只在 q 與 Q 之間有效。
			"q 1 0 0 1 0 100 cm BT /F1 10 Tf 1 0 0 1 100 300 Tm (up) Tj ET Q BT /F1 10 Tf 1 0 0 1 115 300 Tm (down) Tj ET",
			// 額外字距與空格寬度計入結束位置：a、b 各寬 556，空格寬 278。
			"BT /F1 10 Tf 1 0 0 1 100 200 Tm 5 Tc (ab) Tj 0 Tc 1 0 0 1 121.2 200 Tm (c) Tj ET",
			"BT /F1 10 Tf 1 0 0 1 100 180 Tm 5 Tw (a b) Tj 0 Tw 1 0 0 1 119 180 Tm (c) Tj ET",
			// 文字方向改變時換行。
			"BT /F1 10 Tf 0 1 -1 0 124 180 Tm (side) Tj ET",
		}, "\n")),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		"<< /Type /Font /Subtype /Type0 /Encoding /UniCNS-UTF16-H >>",
	)
	result, err := readPDF(context.Background(), path, readOptions{StartPage: 1})
	if want := "[Page 1/1]\nHi all\tA-1\nword two\nnext\nlast\nm2\n設備 狀\nup\ndown\nabc\na bc\nside\n"; err != nil || result.Content != want {
		t.Fatalf("%q %v\nwant %q", result.Content, err, want)
	}
}

// 字型寬度可以逐字列出，也可以用範圍表示；沒有列出的使用預設值。
func TestPDFCompositeFontWidths(t *testing.T) {
	path := writePDF(t,
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		pdfStream("BT /F1 10 Tf 1 0 0 1 100 700 Tm <00410042> Tj 1 0 0 1 109 700 Tm <0061> Tj 1 0 0 1 115 700 Tm <0062> Tj 1 0 0 1 122 700 Tm <0063> Tj ET"),
		"<< /Type /Font /Subtype /Type0 /Encoding /UniCNS-UTF16-H /DescendantFonts [6 0 R] >>",
		"<< /Type /Font /Subtype /CIDFontType2 /DW 500 /W [65 [400 500] 97 97 400 98 2000000000 500] >>",
	)
	result, err := readPDF(context.Background(), path, readOptions{StartPage: 1})
	if err != nil || result.Content != "[Page 1/1]\nABa b c\n" {
		t.Fatalf("%q %v", result.Content, err)
	}
}

// 沒有 Unicode 對照的字型只有字形編號，要明確標示，不能輸出看似文字的內容。
func TestReadPDFMarksUnmappedText(t *testing.T) {
	path := writePDF(t,
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 5 0 R /F2 6 0 R >> >> >>",
		pdfStream("BT /F1 12 Tf <00410042> Tj /F2 12 Tf <8A2D5099> Tj ET"),
		"<< /Type /Font /Subtype /Type0 /Encoding /Identity-H >>",
		"<< /Type /Font /Subtype /Type0 /Encoding /UniCNS-UTF16-H >>",
	)
	root := filepath.Dir(path)
	read := executeDocumentTool(t, NewReadTool(1024*1024, 64*1024), root, "document_read", map[string]any{"path": "sample.pdf"})
	if read.IsError || !strings.HasPrefix(read.Content, "[Page 1/1]\n\uFFFD\uFFFD設備\n") || !strings.Contains(read.Content, "[warning: 2 characters have no Unicode mapping") {
		t.Fatalf("%q", read.Content)
	}
}

// 字型是絕對路徑；不論程式從哪個目錄啟動，都要能建立含中文的 PDF 並讀回相同文字。
func TestCreatePDFWithSystemFont(t *testing.T) {
	if _, found := findSystemFontForText(context.Background(), "設備狀況"); !found {
		t.Skip("這台電腦沒有可嵌入的中文字型")
	}
	root := t.TempDir()
	created := executeDocumentTool(t, NewCreateTool(2*1024*1024, 32*1024*1024), root, "document_create", map[string]any{
		"path": "report.pdf", "format": "pdf", "blocks": []any{map[string]any{"type": "paragraph", "text": "設備狀況正常"}},
	})
	if created.IsError {
		t.Fatal(created.Content)
	}
	read := executeDocumentTool(t, NewReadTool(32*1024*1024, 64*1024), root, "document_read", map[string]any{"path": "report.pdf"})
	if read.IsError || !strings.Contains(read.Content, "設備狀況正常") {
		t.Fatal(read.Content)
	}
	// 合併後的頁面放在表單物件裡，仍要讀得到。
	merged := executeDocumentTool(t, NewPDFPagesTool(1024*1024, 32*1024*1024), root, "pdf_pages", map[string]any{
		"operation": "compose", "output_path": "merged.pdf", "sources": []any{map[string]any{"path": "report.pdf"}, map[string]any{"path": "report.pdf"}},
	})
	if merged.IsError {
		t.Fatal(merged.Content)
	}
	read = executeDocumentTool(t, NewReadTool(32*1024*1024, 64*1024), root, "document_read", map[string]any{"path": "merged.pdf", "end_page": 2})
	if read.IsError || strings.Count(read.Content, "設備狀況正常") != 2 {
		t.Fatal(read.Content)
	}
}
