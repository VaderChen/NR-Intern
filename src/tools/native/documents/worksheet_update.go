package documents

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// worksheetElement 是工作表 XML 中一個元素的位置：start 起為開頭標記，內容在 open 與 closing 之間，
// end 是整個元素之後。自我結束的元素沒有內容，後三者相同。
type worksheetElement struct {
	attributes                []byte
	start, open, closing, end int
	selfClosing               bool
}

// updateWorksheetCells 走訪一次就套用所有更新，其餘內容原樣保留；沒有內容也沒有公式的更新代表清除該儲存格。
// 回傳實際改變的儲存格數。Excel 會把只有格式的儲存格與空白列寫成自我結束的元素，必須以元素為單位處理，
// 不能用「從開頭標記找到下一個結尾標記」，否則會把後面的儲存格一起取代。
func updateWorksheetCells(data []byte, cells map[int]map[int]worksheetCellValue) ([]byte, int, error) {
	table, prefix, found, err := findWorksheetElement(data, 0, "sheetData")
	if err != nil {
		return nil, 0, err
	}
	if !found {
		return nil, 0, fmt.Errorf("worksheet does not contain sheetData")
	}
	output := appendOpenTag(append(make([]byte, 0, len(data)+4096), data[:table.start]...), data, table)
	rows := slices.Sorted(maps.Keys(cells))
	changed, lastRow, lastColumn := 0, 0, 0
	write := func(source worksheetElement, row int) error {
		var added, count int
		output, count, added, err = appendUpdatedRow(output, data, source, prefix, row, cells[row])
		if changed += count; added > 0 {
			lastRow, lastColumn = max(lastRow, row), max(lastColumn, added)
		}
		return err
	}
	copied, previous := table.open, 0
	for offset := table.open; ; {
		current, _, found, err := findWorksheetElement(data[:table.closing], offset, "row")
		if err != nil {
			return nil, 0, err
		}
		if !found {
			break
		}
		number := previous + 1
		if value := tagAttribute(current.attributes, "r"); value != "" {
			number, _ = strconv.Atoi(value)
		}
		if number <= previous {
			return nil, 0, fmt.Errorf("worksheet rows are not in ascending order near row %d", previous)
		}
		previous, offset = number, current.end
		for ; len(rows) > 0 && rows[0] <= number; rows = rows[1:] {
			output = append(output, data[copied:current.start]...)
			copied = current.start
			source := worksheetElement{}
			if rows[0] == number {
				source, copied = current, current.end
			}
			if err := write(source, rows[0]); err != nil {
				return nil, 0, err
			}
		}
	}
	output = append(output, data[copied:table.closing]...)
	for _, row := range rows {
		if err := write(worksheetElement{}, row); err != nil {
			return nil, 0, err
		}
	}
	if table.selfClosing {
		output = append(output, `</`+prefix+`sheetData>`...)
	}
	output = append(output, data[table.closing:]...)
	if lastRow > 0 {
		output = expandWorksheetDimension(output, prefix, lastRow, lastColumn)
	}
	return output, changed, nil
}

// appendUpdatedRow 寫出一列；source 為空代表原本沒有這一列。added 是新增儲存格的最大欄號。
func appendUpdatedRow(output, data []byte, source worksheetElement, prefix string, row int, cells map[int]worksheetCellValue) (_ []byte, changed, added int, err error) {
	rowStart := len(output)
	if source.end == 0 {
		output = append(output, `<`+prefix+`row r="`+strconv.Itoa(row)+`">`...)
	} else {
		output = appendOpenTag(output, data, source)
	}
	columns := slices.Sorted(maps.Keys(cells))
	insert := func(column, style int) bool {
		cell := cells[column]
		if cell.Value == nil && cell.Formula == "" {
			return false
		}
		cell.Style = style
		cellStart := len(output)
		output = appendWorksheetCell(output, column, row, cell)
		if prefix != "" {
			// 內容中的 < 都已跳脫，剩下的都是標記。
			named := strings.NewReplacer("</", "</"+prefix, "<", "<"+prefix).Replace(string(output[cellStart:]))
			output = append(output[:cellStart], named...)
		}
		changed++
		return true
	}
	copied, previous, cleared := source.open, 0, 0
	for offset := source.open; ; {
		current, _, found, err := findWorksheetElement(data[:source.closing], offset, "c")
		if err != nil {
			return nil, 0, 0, err
		}
		if !found {
			break
		}
		number := previous + 1
		reference := tagAttribute(current.attributes, "r")
		if reference != "" {
			_, number = cellCoordinate(reference)
		}
		if number <= previous {
			return nil, 0, 0, fmt.Errorf("worksheet row %d is malformed: cells are not in ascending order", row)
		}
		previous, offset = number, current.end
		for ; len(columns) > 0 && columns[0] <= number; columns = columns[1:] {
			output = append(output, data[copied:current.start]...)
			copied = current.start
			if columns[0] < number {
				if insert(columns[0], 0) {
					added = columns[0]
				}
				continue
			}
			style, _ := strconv.Atoi(tagAttribute(current.attributes, "s"))
			if copied = current.end; !insert(number, style) {
				cleared = number
				changed++
			}
		}
		if reference == "" && copied <= current.start && cleared == number-1 && cleared > 0 {
			// 省略座標代表緊接在前一格之後；前一格清除後要寫明，否則會往前遞補。
			position := current.open - 1 - len(current.attributes)
			output = append(output, data[copied:position]...)
			output = append(output, ` r="`+spreadsheetColumnName(number)+strconv.Itoa(row)+`"`...)
			copied = position
		}
	}
	output = append(output, data[copied:source.closing]...)
	for _, column := range columns {
		if insert(column, 0) {
			added = column
		}
	}
	switch {
	case changed == 0:
		return append(output[:rowStart], data[source.start:source.end]...), 0, 0, nil
	case source.end == 0 || source.selfClosing:
		output = append(output, `</`+prefix+`row>`...)
	default:
		output = append(output, data[source.closing:source.end]...)
	}
	return output, changed, added, nil
}

// appendOpenTag 寫出開頭標記；自我結束的標記改成一般寫法，才能放入內容。
func appendOpenTag(output, data []byte, element worksheetElement) []byte {
	tag := data[element.start:element.open]
	if !element.selfClosing {
		return append(output, tag...)
	}
	return append(append(output, bytes.TrimRight(tag[:len(tag)-2], " \t\r\n")...), '>')
}

// findWorksheetElement 從 offset 起找出下一個名稱為 name 的元素；prefix 是命名空間前綴（含冒號）。
func findWorksheetElement(data []byte, offset int, name string) (element worksheetElement, prefix string, found bool, err error) {
	for {
		next := bytes.IndexByte(data[offset:], '<')
		if next < 0 {
			return worksheetElement{}, "", false, nil
		}
		start := offset + next
		length := markupLength(data[start:])
		if length < 0 {
			return worksheetElement{}, "", false, fmt.Errorf("worksheet XML is malformed near <%s>", name)
		}
		tag := data[start : start+length]
		offset = start + length
		nameEnd := bytes.IndexAny(tag, " \t\r\n/>")
		qualified := string(tag[1:max(nameEnd, 1)])
		prefix, local := "", qualified
		if colon := strings.IndexByte(qualified, ':'); colon >= 0 {
			prefix, local = qualified[:colon+1], qualified[colon+1:]
		}
		if local != name {
			continue
		}
		element = worksheetElement{attributes: tag[nameEnd : len(tag)-1], start: start, open: offset, closing: offset, end: offset}
		if tag[len(tag)-2] == '/' {
			element.selfClosing = true
			return element, prefix, true, nil
		}
		for closing := []byte("</" + qualified); ; {
			next := bytes.Index(data[element.closing:], closing)
			if next < 0 {
				return worksheetElement{}, "", false, fmt.Errorf("worksheet <%s> is not closed", qualified)
			}
			element.closing += next
			rest := data[element.closing+len(closing):]
			if end := bytes.IndexByte(rest, '>'); end >= 0 && endsTagName(rest[0]) {
				element.end = element.closing + len(closing) + end + 1
				return element, prefix, true, nil
			}
			element.closing += len(closing)
		}
	}
}

// markupLength 回傳開頭這個標記、註解或 CDATA 的長度；屬性值內的 > 不算結尾，沒有結束時為 -1。
func markupLength(data []byte) int {
	for _, markup := range []struct{ open, close string }{{"<!--", "-->"}, {"<![CDATA[", "]]>"}, {"<?", "?>"}} {
		if bytes.HasPrefix(data, []byte(markup.open)) {
			end := bytes.Index(data, []byte(markup.close))
			if end < 0 {
				return -1
			}
			return end + len(markup.close)
		}
	}
	quote := byte(0)
	for index, character := range data {
		switch {
		case quote != 0:
			if character == quote {
				quote = 0
			}
		case character == '"' || character == '\'':
			quote = character
		case character == '>':
			return index + 1
		}
	}
	return -1
}
