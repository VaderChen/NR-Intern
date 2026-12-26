package documents

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/phpdave11/gofpdf"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/goregular"
)

var pdfFontIDPattern = regexp.MustCompile(`/F[0-9a-f]{40}`)

// renderFontSample 用同一段文字產生 PDF；字型代號由字寬表計算，內容不同但只是名稱，統一後再比較。
func renderFontSample(t *testing.T, path, text string, subset bool) []byte {
	t.Helper()
	document := gofpdf.New("P", "pt", "Letter", "")
	document.SetCompression(false)
	document.SetCatalogSort(true)
	document.SetCreationDate(time.Unix(0, 0))
	document.SetModificationDate(time.Unix(0, 0))
	if subset {
		data, err := subsetFont(path, text)
		if err != nil {
			t.Fatal(err)
		}
		document.AddUTF8FontFromBytes("DocumentFont", "", data)
	} else {
		document.SetFontLocation(filepath.Dir(path))
		document.AddUTF8Font("DocumentFont", "", filepath.Base(path))
	}
	document.SetFont("DocumentFont", "", 11)
	document.AddPage()
	document.MultiCell(0, 16, "• "+text, "", "L", false)
	var output bytes.Buffer
	if err := document.Output(&output); err != nil {
		t.Fatal(err)
	}
	return pdfFontIDPattern.ReplaceAll(output.Bytes(), []byte("/F"))
}

// 只載入用到的字形時，嵌入的字型、字寬與排版必須與載入整個字型完全相同。
func TestSubsetFontProducesTheSamePDF(t *testing.T) {
	directory := t.TempDir()
	fonts := map[string]string{}
	for name, data := range map[string][]byte{"regular.ttf": goregular.TTF, "italic.ttf": goitalic.TTF} {
		fonts[name] = filepath.Join(directory, name)
		if err := os.WriteFile(fonts[name], data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if match, found := findSystemFontForText(context.Background(), "設備狀況"); found {
		fonts[match.File] = match.path
	}
	for name, path := range fonts {
		for _, text := range []string{
			"A", "Hello, World! 0123456789", "ÀÉîõü Ąčęłńśžż ǺẤ ﬁ½¾", "ΑΒΓ абвгд \t分欄\n換行　全形空白\uFFFD",
			"產線狀況與異常處理方式，包含製令、設備、人員與物料的現況。", strings.Repeat("長文字 mixed 內容 ", 200),
		} {
			whole, reduced := renderFontSample(t, path, text, false), renderFontSample(t, path, text, true)
			if !bytes.Equal(whole, reduced) {
				t.Errorf("%s 以 %.20q 產生的 PDF 不同（%d 與 %d 位元組）", name, text, len(whole), len(reduced))
			}
		}
	}
}

// 結構損壞的字型要回報錯誤，不能中斷程式，也不能產生缺字的結果。
func TestSubsetFontRejectsDamagedFonts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "font.ttf")
	source := goregular.TTF
	try := func(data []byte) error {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := subsetFont(path, "Agé")
		return err
	}
	if err := try(source); err != nil {
		t.Fatal(err)
	}
	for _, length := range []int{0, 5, 12, 100, len(source) / 2} {
		if try(source[:length]) == nil {
			t.Errorf("截斷為 %d 位元組的字型應回報錯誤", length)
		}
	}
	// 逐一改動目錄與各資料表的開頭；可以成功或失敗，但不能讓程式中斷。
	positions := []int{}
	for index := range 12 + 16*int(binary.BigEndian.Uint16(source[4:])) {
		positions = append(positions, index)
	}
	for record := 12; record < 12+16*int(binary.BigEndian.Uint16(source[4:])); record += 16 {
		offset := int(binary.BigEndian.Uint32(source[record+8:]))
		for index := range 60 {
			if offset+index < len(source) {
				positions = append(positions, offset+index)
			}
		}
	}
	for _, position := range positions {
		for _, value := range []byte{0, 0x7F, 0xFF} {
			damaged := bytes.Clone(source)
			damaged[position] = value
			_ = try(damaged)
		}
	}
}
