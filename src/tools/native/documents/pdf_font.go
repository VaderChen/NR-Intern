package documents

import (
	"strings"
	"sync"

	"github.com/ledongthuc/pdf"
	"github.com/phpdave11/gofpdf"
)

// pdfFont 是解讀文字與計算文字寬度所需的字型資料；寬度以千分之一字級為單位。
type pdfFont struct {
	encoding     pdf.TextEncoding
	composite    bool
	widths       map[int]float64
	defaultWidth float64
}

var plainPDFFont = &pdfFont{encoding: rawPDFText{}, defaultWidth: 500}

type rawPDFText struct{}

func (rawPDFText) Decode(raw string) string { return raw }

func newPDFFont(dictionary pdf.Value) *pdfFont {
	font := &pdfFont{encoding: pdfFontEncoding(pdf.Font{V: dictionary}), widths: map[int]float64{}, defaultWidth: 500}
	if dictionary.Key("Subtype").Name() == "Type0" {
		font.composite = true
		font.readCompositeWidths(dictionary.Key("DescendantFonts").Index(0))
		return font
	}
	if missing := dictionary.Key("FontDescriptor").Key("MissingWidth"); missing.Kind() != pdf.Null {
		font.defaultWidth = missing.Float64()
	}
	widths := dictionary.Key("Widths")
	if widths.Kind() != pdf.Array {
		font.widths = standardFontWidths(dictionary.Key("BaseFont").Name())
		return font
	}
	scale := 1.0
	if dictionary.Key("Subtype").Name() == "Type3" { // Type3 的寬度以自己的座標表示。
		scale = dictionary.Key("FontMatrix").Index(0).Float64() * 1_000
	}
	first := int(dictionary.Key("FirstChar").Int64())
	for index := range min(widths.Len(), 256) {
		font.widths[first+index] = widths.Index(index).Float64() * scale
	}
	return font
}

// readCompositeWidths 讀取「起始 [寬度…]」與「起始 結束 寬度」兩種寫法。
func (f *pdfFont) readCompositeWidths(descendant pdf.Value) {
	f.defaultWidth = 1_000
	if width := descendant.Key("DW"); width.Kind() != pdf.Null {
		f.defaultWidth = width.Float64()
	}
	widths := descendant.Key("W")
	remaining := 1 << 17 // 字碼最多兩個位元組；損壞的檔案可能重複列出很大的範圍。
	for index := 0; index+1 < widths.Len() && remaining > 0; {
		first := max(int(widths.Index(index).Int64()), 0)
		if list := widths.Index(index + 1); list.Kind() == pdf.Array {
			count := min(list.Len(), remaining)
			for offset := range count {
				f.widths[first+offset] = list.Index(offset).Float64()
			}
			remaining -= count
			index += 2
			continue
		}
		last, width := int(widths.Index(index+1).Int64()), widths.Index(index+2).Float64()
		for code := first; code <= last && remaining > 0; code++ {
			f.widths[code] = width
			remaining--
		}
		index += 3
	}
}

// measure 回傳字碼數、總寬度與空格數；空格只計單一位元組的字碼，與 PDF 的字距規則一致。
func (f *pdfFont) measure(raw string) (count int, width float64, spaces int) {
	for raw != "" {
		size := 1
		if f.composite {
			size = min(2, len(raw))
			if mapped, ok := f.encoding.(*characterMap); ok {
				size = mapped.codeWidth(raw)
			}
		} else if raw[0] == ' ' {
			spaces++
		}
		found, exists := f.widths[codeNumber(raw[:size])]
		if !exists {
			found = f.defaultWidth
		}
		width += found
		count++
		raw = raw[size:]
	}
	return count, width, spaces
}

var (
	standardWidthsLock sync.Mutex
	standardWidths     = map[string]map[int]float64{}
)

// standardFontWidths 提供標準字型的寬度；使用這些字型的 PDF 可以不附寬度資料。
func standardFontWidths(baseFont string) map[int]float64 {
	name := strings.ToLower(baseFont)
	family := "Helvetica"
	switch {
	case strings.Contains(name, "courier"):
		family = "Courier"
	case strings.Contains(name, "times"):
		family = "Times"
	}
	style := ""
	if strings.Contains(name, "bold") {
		style += "B"
	}
	if strings.Contains(name, "italic") || strings.Contains(name, "oblique") {
		style += "I"
	}
	standardWidthsLock.Lock()
	defer standardWidthsLock.Unlock()
	if widths, found := standardWidths[family+style]; found {
		return widths
	}
	document := gofpdf.New("P", "pt", "A4", "")
	document.SetFont(family, style, 1_000)
	widths := make(map[int]float64, 224)
	for code := 32; code < 256; code++ {
		widths[code] = document.GetStringWidth(string([]byte{byte(code)}))
	}
	standardWidths[family+style] = widths
	return widths
}
