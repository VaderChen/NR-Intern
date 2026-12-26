package documents

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// subsetFont 從 TrueType 字型檔挑出 text 用到的字形，組成內容相同的小字型。PDF 函式庫會把整個字型讀進記憶體，
// 並為每個字建立兩次對照表；CJK 字型有數萬字、二十多 MB，實際只用到幾百字。
//
// 字形依原本的順序重新編號，函式庫之後挑選字形的結果與使用整個字型時相同。結構不符合預期時回傳錯誤，
// 由呼叫端改用原檔。
func subsetFont(path, text string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFontFileBytes {
		return nil, fmt.Errorf("font must be a regular file within the %d byte safety limit", maxFontFileBytes)
	}
	font := &fontFile{input: io.NewSectionReader(file, 0, info.Size()), tables: map[string]fontRange{}}
	if err := font.readDirectory(); err != nil {
		return nil, err
	}
	// 函式庫會列出前 255 個字元的寬度，不論是否用到；項目符號由程式加入，不在 text 中。
	runes := []rune(text + "•")
	for character := rune(0); character < 256; character++ {
		runes = append(runes, character)
	}
	characters, err := font.characterGlyphs(runes)
	if err != nil {
		return nil, err
	}
	return font.subset(characters)
}

type fontRange struct{ offset, length int64 }

type fontFile struct {
	input  *io.SectionReader
	tables map[string]fontRange
}

func (f *fontFile) read(offset, length int64) ([]byte, error) {
	if offset < 0 || length < 0 || offset+length > f.input.Size() {
		return nil, fmt.Errorf("font table is outside the file")
	}
	data := make([]byte, length)
	_, err := f.input.ReadAt(data, offset)
	if err == io.EOF {
		err = nil
	}
	return data, err
}

func (f *fontFile) table(name string) ([]byte, error) {
	return f.read(f.tables[name].offset, f.tables[name].length)
}

func (f *fontFile) readDirectory() error {
	header, err := f.read(0, 12)
	if err != nil {
		return err
	}
	if version := binary.BigEndian.Uint32(header); version != 0x00010000 && version != 0x74727565 {
		return fmt.Errorf("not a TrueType font")
	}
	records, err := f.read(12, int64(binary.BigEndian.Uint16(header[4:]))*16)
	if err != nil {
		return err
	}
	for ; len(records) > 0; records = records[16:] {
		f.tables[string(records[:4])] = fontRange{int64(binary.BigEndian.Uint32(records[8:])), int64(binary.BigEndian.Uint32(records[12:]))}
	}
	for name, minimum := range map[string]int64{"head": 54, "hhea": 36, "maxp": 6, "name": 6, "post": 32, "OS/2": 78, "cmap": 4, "hmtx": 4, "loca": 4, "glyf": 1} {
		if f.tables[name].length < minimum {
			return fmt.Errorf("font table %s is missing or incomplete", name)
		}
	}
	return nil
}

type characterGlyph struct{ character, glyph int }

// characterGlyphs 依字元順序列出 cmap 收錄的字元與字形；與函式庫使用同一個 Unicode 對照表（format 4）。
func (f *fontFile) characterGlyphs(runes []rune) ([]characterGlyph, error) {
	cmap := f.tables["cmap"]
	header, err := f.read(cmap.offset, 4)
	if err != nil {
		return nil, err
	}
	records, err := f.read(cmap.offset+4, int64(binary.BigEndian.Uint16(header[2:]))*8)
	if err != nil {
		return nil, err
	}
	var table []byte
	for ; len(records) > 0 && table == nil; records = records[8:] {
		platform, encoding := binary.BigEndian.Uint16(records), binary.BigEndian.Uint16(records[2:])
		if platform != 0 && (platform != 3 || encoding != 1) {
			continue
		}
		offset := cmap.offset + int64(binary.BigEndian.Uint32(records[4:]))
		start, err := f.read(offset, 4)
		if err != nil {
			return nil, err
		}
		if binary.BigEndian.Uint16(start) == 4 {
			if table, err = f.read(offset, int64(binary.BigEndian.Uint16(start[2:]))); err != nil {
				return nil, err
			}
		}
	}
	if len(table) < 16 {
		return nil, fmt.Errorf("font has no Unicode character map")
	}
	value := func(position int) int { return int(binary.BigEndian.Uint16(table[position:])) }
	segments := value(6) / 2
	ends, starts := 14, 16+segments*2
	deltas, offsets := starts+segments*2, starts+segments*4
	if offsets+segments*2 > len(table) {
		return nil, fmt.Errorf("font character map is incomplete")
	}
	slices.Sort(runes)
	result := make([]characterGlyph, 0, len(runes))
	segment := 0
	for _, character := range slices.Compact(runes) {
		if character >= 0xFFFF {
			break
		}
		for segment < segments && value(ends+segment*2) < int(character) {
			segment++
		}
		if segment == segments || value(starts+segment*2) > int(character) {
			continue
		}
		glyph := int(character)
		if offset := value(offsets + segment*2); offset != 0 {
			position := offsets + segment*2 + offset + (int(character)-value(starts+segment*2))*2
			if glyph = 0; position+2 <= len(table) {
				glyph = value(position)
			}
			if glyph == 0 {
				result = append(result, characterGlyph{int(character), 0})
				continue
			}
		}
		result = append(result, characterGlyph{int(character), (glyph + value(deltas+segment*2)) & 0xFFFF})
	}
	return result, nil
}

func (f *fontFile) subset(characters []characterGlyph) ([]byte, error) {
	contents := map[string][]byte{}
	for _, name := range []string{"head", "hhea", "maxp", "name", "OS/2", "cvt ", "fpgm", "prep", "gasp", "hmtx", "loca"} {
		if f.tables[name].length == 0 {
			continue
		}
		data, err := f.table(name)
		if err != nil {
			return nil, err
		}
		contents[name] = data
	}
	var err error
	if contents["post"], err = f.read(f.tables["post"].offset, 32); err != nil {
		return nil, err
	}
	head, metrics, locations := contents["head"], contents["hmtx"], contents["loca"]
	glyphCount := int(binary.BigEndian.Uint16(contents["maxp"][4:]))
	metricCount := int(binary.BigEndian.Uint16(contents["hhea"][34:]))
	if metricCount == 0 || metricCount > glyphCount || len(metrics) < metricCount*4+(glyphCount-metricCount)*2 {
		return nil, fmt.Errorf("font metrics are incomplete")
	}
	width := 2 << (binary.BigEndian.Uint16(head[50:]) & 1)
	if len(locations) < (glyphCount+1)*width {
		return nil, fmt.Errorf("font glyph index is incomplete")
	}
	location := func(glyph int) int64 {
		if width == 2 {
			return int64(binary.BigEndian.Uint16(locations[glyph*2:])) * 2
		}
		return int64(binary.BigEndian.Uint32(locations[glyph*4:]))
	}
	// 組合字形由其他字形拼成，一併保留。
	outlines, pending := map[int][]byte{}, []int{0}
	for _, character := range characters {
		pending = append(pending, character.glyph)
	}
	for len(pending) > 0 {
		glyph := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, seen := outlines[glyph]; seen {
			continue
		}
		if glyph >= glyphCount {
			return nil, fmt.Errorf("font glyph %d does not exist", glyph)
		}
		start, end := location(glyph), location(glyph+1)
		if end < start || end > f.tables["glyf"].length {
			return nil, fmt.Errorf("font glyph %d is outside the table", glyph)
		}
		outline, err := f.read(f.tables["glyf"].offset+start, end-start)
		if err != nil {
			return nil, err
		}
		outlines[glyph] = outline
		err = eachGlyphComponent(outline, func(component []byte) { pending = append(pending, int(binary.BigEndian.Uint16(component))) })
		if err != nil {
			return nil, err
		}
	}
	glyphs := make([]int, 0, len(outlines))
	for glyph := range outlines {
		glyphs = append(glyphs, glyph)
	}
	slices.Sort(glyphs)
	numbers := make(map[int]int, len(glyphs))
	for number, glyph := range glyphs {
		numbers[glyph] = number
	}
	var newMetrics, newLocations, newOutlines []byte
	for _, glyph := range glyphs {
		if glyph < metricCount {
			newMetrics = append(newMetrics, metrics[glyph*4:glyph*4+4]...)
		} else {
			bearing := metricCount*4 + (glyph-metricCount)*2
			newMetrics = append(append(newMetrics, metrics[metricCount*4-4:metricCount*4-2]...), metrics[bearing:bearing+2]...)
		}
		newLocations = binary.BigEndian.AppendUint32(newLocations, uint32(len(newOutlines)))
		start := len(newOutlines)
		newOutlines = append(newOutlines, outlines[glyph]...)
		_ = eachGlyphComponent(newOutlines[start:], func(component []byte) {
			binary.BigEndian.PutUint16(component, uint16(numbers[int(binary.BigEndian.Uint16(component))]))
		})
	}
	newLocations = binary.BigEndian.AppendUint32(newLocations, uint32(len(newOutlines)))
	contents["hmtx"], contents["loca"], contents["glyf"] = newMetrics, newLocations, newOutlines
	binary.BigEndian.PutUint16(head[50:], 1)
	binary.BigEndian.PutUint16(contents["hhea"][34:], uint16(len(glyphs)))
	binary.BigEndian.PutUint16(contents["maxp"][4:], uint16(len(glyphs)))
	for index := range characters {
		characters[index].glyph = numbers[characters[index].glyph]
	}
	if contents["cmap"], err = encodeCharacterMap(characters); err != nil {
		return nil, err
	}
	return encodeFontTables(contents), nil
}

// eachGlyphComponent 逐一傳入組合字形中元件編號所在的位元組；一般字形沒有元件。
func eachGlyphComponent(outline []byte, visit func(component []byte)) error {
	if len(outline) < 10 || outline[0]&0x80 == 0 {
		return nil
	}
	for position := 10; ; {
		if position+4 > len(outline) {
			return fmt.Errorf("font composite glyph is incomplete")
		}
		flags := binary.BigEndian.Uint16(outline[position:])
		visit(outline[position+2 : position+4])
		position += 6
		if flags&0x1 != 0 {
			position += 2
		}
		switch {
		case flags&0x8 != 0:
			position += 2
		case flags&0x40 != 0:
			position += 4
		case flags&0x80 != 0:
			position += 8
		}
		if flags&0x20 == 0 {
			return nil
		}
	}
}

// encodeCharacterMap 產生只含這些字元的 format 4 對照表；字元與字形都連續的合為一段。
func encodeCharacterMap(characters []characterGlyph) ([]byte, error) {
	type segment struct{ start, end, delta int }
	segments := []segment{}
	for _, character := range characters {
		delta := character.glyph - character.character
		if last := len(segments) - 1; last >= 0 && segments[last].end+1 == character.character && segments[last].delta == delta {
			segments[last].end++
			continue
		}
		segments = append(segments, segment{character.character, character.character, delta})
	}
	segments = append(segments, segment{0xFFFF, 0xFFFF, 1})
	length := 16 + len(segments)*8
	if length > 0xFFFF {
		return nil, fmt.Errorf("text uses too many separate character ranges")
	}
	output := []byte{0, 0, 0, 1, 0, 3, 0, 1, 0, 0, 0, 12}
	put := func(value int) { output = binary.BigEndian.AppendUint16(output, uint16(value)) }
	// searchRange 等三個欄位只供二分搜尋，函式庫不使用。
	for _, value := range []int{4, length, 0, len(segments) * 2, 0, 0, 0} {
		put(value)
	}
	for _, current := range segments {
		put(current.end)
	}
	put(0)
	for _, current := range segments {
		put(current.start)
	}
	for _, current := range segments {
		put(current.delta)
	}
	for range segments {
		put(0)
	}
	return output, nil
}

func encodeFontTables(contents map[string][]byte) []byte {
	names := make([]string, 0, len(contents))
	size := 12
	for name, data := range contents {
		names = append(names, name)
		size += 16 + len(data) + 3
	}
	slices.SortFunc(names, strings.Compare)
	output := make([]byte, 0, size)
	output = binary.BigEndian.AppendUint32(output, 0x00010000)
	output = binary.BigEndian.AppendUint16(output, uint16(len(names)))
	output = append(output, make([]byte, 6)...)
	offset := 12 + len(names)*16
	for _, name := range names {
		output = append(append(output, name...), 0, 0, 0, 0)
		output = binary.BigEndian.AppendUint32(output, uint32(offset))
		output = binary.BigEndian.AppendUint32(output, uint32(len(contents[name])))
		offset += (len(contents[name]) + 3) &^ 3
	}
	for _, name := range names {
		output = append(output, contents[name]...)
		output = append(output, make([]byte, -len(contents[name])&3)...)
	}
	return output
}
