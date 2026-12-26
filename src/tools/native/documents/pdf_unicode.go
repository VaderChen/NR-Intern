package documents

import (
	"encoding/binary"
	"encoding/hex"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

const maxCharacterMapBytes = 8 * 1024 * 1024

// characterMap 是字型的 ToUnicode 對照表，把內容中的字碼換成文字。
//
// 函式庫的實作換算範圍時只遞增最後一個位元組，跨過 256 個字的範圍（中文字型幾乎都是，包括
// document_create 建立的 PDF）會讀成其他文字；每個字也都要逐一比對整份清單。
type characterMap struct {
	spaces     []codeRange
	ranges     []codeRange
	characters map[string]string
}

type codeRange struct {
	low, high string
	// first 是範圍內第一個字碼對應的 UTF-16BE 文字，其餘依序遞增；each 則逐一列出。
	first string
	each  []string
}

func (r codeRange) contains(code string) bool {
	if len(code) != len(r.low) || len(code) != len(r.high) {
		return false
	}
	for index := range len(code) {
		if code[index] < r.low[index] || code[index] > r.high[index] {
			return false
		}
	}
	return true
}

func codeNumber(code string) int {
	number := 0
	for index := range len(code) {
		number = number<<8 | int(code[index])
	}
	return number
}

func (m *characterMap) Decode(raw string) string {
	var output strings.Builder
	for raw != "" {
		width := m.codeWidth(raw)
		code := raw[:width]
		raw = raw[width:]
		text, found := m.characters[code]
		if !found {
			text = m.lookup(code)
			m.characters[code] = text
		}
		output.WriteString(text)
	}
	return output.String()
}

func (m *characterMap) codeWidth(raw string) int {
	for width := 1; width <= min(4, len(raw)); width++ {
		for _, space := range m.spaces {
			if space.contains(raw[:width]) {
				return width
			}
		}
	}
	return 1
}

func (m *characterMap) lookup(code string) string {
	for _, item := range m.ranges {
		if len(code) != len(item.low) || code < item.low || code > item.high {
			continue
		}
		offset := codeNumber(code) - codeNumber(item.low)
		if item.each != nil {
			if offset < len(item.each) {
				return utf16Text(item.each[offset])
			}
			continue
		}
		units := []byte(item.first)
		if len(units) == 1 {
			units = []byte{0, units[0]}
		}
		if len(units) < 2 {
			continue
		}
		last := units[len(units)-2:]
		binary.BigEndian.PutUint16(last, binary.BigEndian.Uint16(last)+uint16(offset))
		return utf16Text(string(units))
	}
	return string(utf8.RuneError)
}

func utf16Text(raw string) string {
	if len(raw) == 1 {
		return string(rune(raw[0]))
	}
	units := make([]uint16, 0, len(raw)/2)
	for index := 0; index+1 < len(raw); index += 2 {
		units = append(units, uint16(raw[index])<<8|uint16(raw[index+1]))
	}
	return string(utf16.Decode(units))
}

// readCharacterMap 沒有可用的對照資料時回傳 nil。
func readCharacterMap(stream pdf.Value) *characterMap {
	if stream.Kind() != pdf.Stream {
		return nil
	}
	reader := stream.Reader()
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxCharacterMapBytes))
	if err != nil && len(data) == 0 {
		return nil
	}
	return readCharacterMapText(string(data))
}

func readCharacterMapText(data string) *characterMap {
	result := &characterMap{characters: map[string]string{}}
	for tokens := (characterMapTokens{data: data}); tokens.next(); {
		values := tokens.values
		switch tokens.operator {
		case "endcodespacerange":
			for ; len(values) >= 2; values = values[2:] {
				result.spaces = append(result.spaces, codeRange{low: values[0].text, high: values[1].text})
			}
		case "endbfchar":
			for ; len(values) >= 2; values = values[2:] {
				result.characters[values[0].text] = utf16Text(values[1].text)
			}
		case "endbfrange":
			for ; len(values) >= 3; values = values[3:] {
				result.ranges = append(result.ranges, codeRange{low: values[0].text, high: values[1].text, first: values[2].text, each: values[2].items})
			}
		}
	}
	if len(result.characters) == 0 && len(result.ranges) == 0 {
		return nil
	}
	if len(result.spaces) == 0 {
		result.spaces = []codeRange{{low: "\x00\x00", high: "\xff\xff"}}
	}
	return result
}

type characterMapValue struct {
	text  string
	items []string
}

// characterMapTokens 只辨識對照表用到的語法：十六進位字串、陣列與運算子。
type characterMapTokens struct {
	data     string
	operator string
	values   []characterMapValue
}

// next 前進到下一個運算子，values 是上一個運算子之後出現的字串與陣列。
func (t *characterMapTokens) next() bool {
	t.values = nil
	var array *[]string
	for t.data != "" {
		switch character := t.data[0]; {
		case character == '%':
			_, t.data, _ = strings.Cut(t.data, "\n")
		case strings.HasPrefix(t.data, "<<"):
			t.data = t.data[2:]
		case character == '<':
			var digits string
			digits, t.data, _ = strings.Cut(t.data[1:], ">")
			text := hexText(digits)
			if array != nil {
				*array = append(*array, text)
			} else {
				t.values = append(t.values, characterMapValue{text: text})
			}
		case character == '[':
			t.data = t.data[1:]
			t.values = append(t.values, characterMapValue{items: []string{}})
			array = &t.values[len(t.values)-1].items
		case character == ']':
			t.data = t.data[1:]
			array = nil
		case character == '(':
			_, t.data, _ = strings.Cut(t.data, ")")
		case strings.IndexByte(" \t\r\n\f\x00>){}", character) >= 0:
			t.data = t.data[1:]
		default:
			end := strings.IndexAny(t.data[1:], " \t\r\n\f\x00<>[](){}/%") + 1
			if end == 0 {
				end = len(t.data)
			}
			word := t.data[:end]
			t.data = t.data[end:]
			if character >= 'a' && character <= 'z' {
				t.operator = word
				return true
			}
		}
	}
	return false
}

func hexText(digits string) string {
	digits = strings.Join(strings.Fields(digits), "")
	if len(digits)%2 == 1 {
		digits += "0"
	}
	decoded, err := hex.DecodeString(digits)
	if err != nil {
		return ""
	}
	return string(decoded)
}

// utf16PDFText 用於以 UTF-16BE 作為字碼的內建編碼（例如 UniCNS-UTF16-H、UniGB-UCS2-H）。
type utf16PDFText struct{}

func (utf16PDFText) Decode(raw string) string { return utf16Text(raw) }

// unmappedPDFText 用於只有字形編號、沒有 Unicode 對照的字型；原始位元組不是文字，不能直接輸出。
type unmappedPDFText struct{}

func (unmappedPDFText) Decode(raw string) string {
	return strings.Repeat(string(utf8.RuneError), (len(raw)+1)/2)
}

func pdfFontEncoding(font pdf.Font) pdf.TextEncoding {
	name := font.V.Key("Encoding").Name()
	if mapped := readCharacterMap(font.V.Key("ToUnicode")); mapped != nil {
		return mapped
	}
	switch {
	case strings.HasPrefix(name, "Uni") && (strings.Contains(name, "-UTF16-") || strings.Contains(name, "-UCS2-")):
		return utf16PDFText{}
	case font.V.Key("Subtype").Name() == "Type0":
		return unmappedPDFText{}
	}
	return font.Encoder()
}

// kangxiRadicals 依序對應 U+2F00 到 U+2FD5。macOS 等產生的 PDF 會把「用」對照成外形相同的部首
// 「⽤」，照原樣輸出會搜尋不到，也與使用者輸入的文字不同。
var kangxiRadicals = []rune("一丨丶丿乙亅二亠人儿入八冂冖冫几凵刀力勹匕匚匸十卜卩厂厶又口囗土士夂夊夕大女子宀寸小尢尸屮山巛工己巾干幺广廴廾弋弓彐彡彳心戈戶手支攴文斗斤方无日曰月木欠止歹殳毋比毛氏气水火爪父爻爿片牙牛犬玄玉瓜瓦甘生用田疋疒癶白皮皿目矛矢石示禸禾穴立竹米糸缶网羊羽老而耒耳聿肉臣自至臼舌舛舟艮色艸虍虫血行衣襾見角言谷豆豕豸貝赤走足身車辛辰辵邑酉釆里金長門阜隶隹雨靑非面革韋韭音頁風飛食首香馬骨高髟鬥鬯鬲鬼魚鳥鹵鹿麥麻黃黍黑黹黽鼎鼓鼠鼻齊齒龍龜龠")

var pdfLigatures = strings.NewReplacer("ﬀ", "ff", "ﬁ", "fi", "ﬂ", "fl", "ﬃ", "ffi", "ﬄ", "ffl", "ﬅ", "st", "ﬆ", "st")

func normalizePDFText(text string) string {
	if strings.Contains(text, "\xef\xac") { // U+FB00 起的連字。
		text = pdfLigatures.Replace(text)
	}
	if !strings.Contains(text, "\xe2\xbc") && !strings.Contains(text, "\xe2\xbd") && !strings.Contains(text, "\xe2\xbe") && !strings.Contains(text, "\xe2\xbf") {
		return text
	}
	return strings.Map(func(character rune) rune {
		if index := int(character) - 0x2F00; index >= 0 && index < len(kangxiRadicals) {
			return kangxiRadicals[index]
		}
		return character
	}, text)
}
