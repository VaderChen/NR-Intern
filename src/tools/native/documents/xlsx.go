package documents

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type workbookSheet struct {
	Name  string
	Part  string
	Index int
}

type spreadsheetRow struct {
	Number int
	Cells  []spreadsheetCell
}

type spreadsheetCell struct {
	Reference string
	Value     string
	Formula   string
	// shared 代表 Value 是共用字串的索引，由 resolveSharedStrings 換成文字。
	shared bool
}

func (c spreadsheetCell) empty() bool {
	return c.Reference == "" && c.Value == "" && c.Formula == ""
}

// minimumLength 是這一列輸出的最少位元組數；共用字串尚未換成文字，不計內容。
func (r spreadsheetRow) minimumLength() int {
	length := len("R1:\n")
	for _, cell := range r.Cells {
		if cell.shared && cell.Reference == "" {
			continue // 換成文字後若是空的會被省略。
		}
		length += len(cell.Reference) + len(` ="" |`)
		if !cell.shared {
			length += len(cell.Value)
		}
	}
	return length
}

func inspectXLSX(ctx context.Context, filePath string, base documentInspection) (documentInspection, error) {
	archive, err := openOfficeArchive(filePath)
	if err != nil {
		return documentInspection{}, err
	}
	defer archive.Close()
	sheets, err := workbookSheets(archive)
	if err != nil {
		return documentInspection{}, err
	}
	base.Metadata = officeMetadata(archive)
	base.SheetCount = len(sheets)
	base.Sections = make([]documentSection, 0, len(sheets))
	for _, sheet := range sheets {
		if err := ctx.Err(); err != nil {
			return documentInspection{}, err
		}
		rows, columns := 0, 0
		if part, readErr := archive.stream(sheet.Part); readErr == nil {
			rows, columns = worksheetDimension(part)
			_ = part.Close()
		}
		base.Sections = append(base.Sections, documentSection{
			Name: sheet.Name, Kind: "worksheet", Index: sheet.Index, Rows: rows, Columns: columns,
		})
	}
	return base, nil
}

func readXLSX(ctx context.Context, filePath string, options readOptions) (documentReadResult, error) {
	archive, err := openOfficeArchive(filePath)
	if err != nil {
		return documentReadResult{}, err
	}
	defer archive.Close()
	sheets, err := workbookSheets(archive)
	if err != nil {
		return documentReadResult{}, err
	}
	if len(sheets) == 0 {
		return documentReadResult{}, fmt.Errorf("XLSX does not contain any worksheets")
	}
	selected, err := selectWorkbookSheet(sheets, options.Section)
	if err != nil {
		return documentReadResult{}, err
	}
	startRow := options.StartRow
	endRow := options.EndRow
	if endRow == 0 {
		endRow = startRow + 199
	}
	if endRow < startRow {
		return documentReadResult{}, fmt.Errorf("end_row must be greater than or equal to start_row")
	}
	part, err := archive.stream(selected.Part)
	if err != nil {
		return documentReadResult{}, err
	}
	rows, totalRows, totalColumns, err := extractWorksheetRows(ctx, part, startRow, endRow, options.StopAfter)
	_ = part.Close()
	if err != nil {
		return documentReadResult{}, fmt.Errorf("read XLSX worksheet %s: %w", selected.Name, err)
	}
	rows, err = resolveSharedStrings(ctx, archive, rows)
	if err != nil {
		return documentReadResult{}, fmt.Errorf("parse XLSX shared strings: %w", err)
	}
	var output strings.Builder
	output.WriteString(fmt.Sprintf("[Excel sheet: %s; rows %d-%d", selected.Name, startRow, endRow))
	if totalRows > 0 {
		output.WriteString(fmt.Sprintf("/%d", totalRows))
	}
	output.WriteString("]\n")
	if len(rows) == 0 {
		output.WriteString("[no populated cells in selected row range]\n")
	}
	for _, row := range rows {
		if options.StopAfter > 0 && output.Len() > options.StopAfter {
			break
		}
		output.WriteString(fmt.Sprintf("R%d:", row.Number))
		for _, cell := range row.Cells {
			output.WriteByte(' ')
			output.WriteString(cell.Reference)
			if options.IncludeFormula && cell.Formula != "" {
				output.WriteString(" formula=")
				output.WriteString(strconv.Quote(cell.Formula))
				output.WriteString(" value=")
			} else {
				output.WriteByte('=')
			}
			output.WriteString(strconv.Quote(cell.Value))
			output.WriteString(" |")
		}
		output.WriteByte('\n')
	}
	return documentReadResult{
		Format:  string(formatXLSX),
		Content: output.String(),
		Details: map[string]any{
			"sheet":       selected.Name,
			"sheet_index": selected.Index,
			"start_row":   startRow,
			"end_row":     endRow,
			"total_rows":  totalRows,
			"columns":     totalColumns,
			"rows_read":   len(rows),
		},
	}, nil
}

func workbookSheets(archive *officeArchive) ([]workbookSheet, error) {
	workbook, err := archive.read("xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	relationships, err := archive.read("xl/_rels/workbook.xml.rels")
	if err != nil {
		return nil, err
	}
	targets := relationshipTargets(relationships, "xl")
	decoder := xml.NewDecoder(bytes.NewReader(workbook))
	result := []workbookSheet{}
	for {
		token, decodeErr := decoder.Token()
		if decodeErr == io.EOF {
			break
		}
		if decodeErr != nil {
			return nil, fmt.Errorf("parse XLSX workbook: %w", decodeErr)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "sheet" {
			continue
		}
		name := xmlAttribute(start, "name")
		relationshipID := xmlRelationshipID(start)
		part := targets[relationshipID]
		if name == "" || part == "" || !archive.has(part) {
			continue
		}
		result = append(result, workbookSheet{Name: name, Part: part, Index: len(result) + 1})
	}
	return result, nil
}

func selectWorkbookSheet(sheets []workbookSheet, requested string) (workbookSheet, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return sheets[0], nil
	}
	if index, err := strconv.Atoi(requested); err == nil && index >= 1 && index <= len(sheets) {
		return sheets[index-1], nil
	}
	for _, sheet := range sheets {
		if strings.EqualFold(sheet.Name, requested) {
			return sheet, nil
		}
	}
	names := make([]string, 0, len(sheets))
	for _, sheet := range sheets {
		names = append(names, sheet.Name)
	}
	return workbookSheet{}, fmt.Errorf("XLSX worksheet %q not found; available worksheets: %s", requested, strings.Join(names, ", "))
}

// worksheetDimension 讀取工作表宣告的範圍。依格式規定它在 sheetData 之前，沒有宣告時不必掃描全部資料。
func worksheetDimension(reader io.Reader) (rows, columns int) {
	decoder := xml.NewDecoder(reader)
	for {
		token, err := decoder.Token()
		if err != nil {
			return 0, 0
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "dimension":
			return dimensionCorner(start)
		case "sheetData":
			return 0, 0
		}
	}
}

func dimensionCorner(dimension xml.StartElement) (rows, columns int) {
	reference := xmlAttribute(dimension, "ref")
	if separator := strings.LastIndex(reference, ":"); separator >= 0 {
		reference = reference[separator+1:]
	}
	return cellCoordinate(reference)
}

func cellCoordinate(reference string) (row, column int) {
	for _, character := range strings.ToUpper(reference) {
		switch {
		case unicode.IsLetter(character):
			column = column*26 + int(character-'A'+1)
		case unicode.IsDigit(character):
			row = row*10 + int(character-'0')
		}
	}
	return row, column
}

// resolveSharedStrings 只解析這次讀取的儲存格用到的共用字串。
func resolveSharedStrings(ctx context.Context, archive *officeArchive, rows []spreadsheetRow) ([]spreadsheetRow, error) {
	wanted := map[int]string{}
	last := -1
	for _, row := range rows {
		for _, cell := range row.Cells {
			if index, err := strconv.Atoi(cell.Value); cell.shared && err == nil && index >= 0 {
				wanted[index] = cell.Value // 索引不存在時保留原值。
				last = max(last, index)
			}
		}
	}
	if last < 0 || !archive.has("xl/sharedStrings.xml") {
		return rows, nil
	}
	part, err := archive.stream("xl/sharedStrings.xml")
	if err != nil {
		return nil, err
	}
	defer part.Close()
	if err := collectSharedStrings(ctx, part, wanted, last); err != nil {
		return nil, err
	}
	for index := range rows {
		row := &rows[index]
		for position := range row.Cells {
			cell := &row.Cells[position]
			if index, err := strconv.Atoi(cell.Value); cell.shared && err == nil && index >= 0 {
				cell.Value = wanted[index]
			}
		}
		row.Cells = slices.DeleteFunc(row.Cells, spreadsheetCell.empty)
	}
	return slices.DeleteFunc(rows, func(row spreadsheetRow) bool { return len(row.Cells) == 0 }), nil
}

// collectSharedStrings 以索引對應的文字取代 wanted 的值，讀到 last 就結束。
func collectSharedStrings(ctx context.Context, part *limitedPart, wanted map[int]string, last int) error {
	stream := newPartStream(ctx, part)
	current := 0
	skip := func() error {
		return stream.skipElements("si", func([]byte) bool {
			if _, found := wanted[current]; found {
				return true
			}
			current++
			return false
		})
	}
	for current <= last {
		if err := ctx.Err(); err != nil {
			return err
		}
		token, err := stream.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		if start.Name.Local == "si" {
			value, err := collectElementText(stream.Decoder, start)
			if err != nil {
				return err
			}
			if _, found := wanted[current]; found {
				wanted[current] = value
			}
			current++
		}
		if start.Name.Local == "si" || start.Name.Local == "sst" {
			if err := skip(); err != nil {
				return err
			}
		}
	}
	return nil
}

// extractWorksheetRows 依序讀取工作表，跳過 startRow 之前的列，讀完 endRow 就結束。共用字串只記下索引。
// 內容確定會超過 stopAfter 時提早結束；0 代表需要完整範圍。
func extractWorksheetRows(ctx context.Context, part *limitedPart, startRow, endRow, stopAfter int) (rows []spreadsheetRow, totalRows, totalColumns int, err error) {
	stream := newPartStream(ctx, part)
	rows = []spreadsheetRow{}
	currentRow, written := 0, 0
	number := func(value string) int {
		if parsed, _ := strconv.Atoi(value); parsed != 0 {
			return parsed
		}
		return currentRow + 1
	}
	skip := func() error {
		return stream.skipElements("row", func(attributes []byte) bool {
			next := number(tagAttribute(attributes, "r"))
			if next >= startRow {
				return true
			}
			currentRow = next
			return false
		})
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, 0, err
		}
		token, err := stream.Token()
		if err == io.EOF {
			return rows, totalRows, totalColumns, nil
		}
		if err != nil {
			return nil, 0, 0, err
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "dimension":
			totalRows, totalColumns = dimensionCorner(start)
		case "sheetData":
			if err := skip(); err != nil {
				return nil, 0, 0, err
			}
		case "row":
			currentRow = number(xmlAttribute(start, "r"))
			if currentRow > endRow {
				return rows, totalRows, totalColumns, nil
			}
			row, err := decodeSpreadsheetRow(stream.Decoder, start, currentRow)
			if err != nil {
				return nil, 0, 0, err
			}
			if currentRow >= startRow && len(row.Cells) > 0 {
				rows = append(rows, row)
				written += row.minimumLength()
			}
			if currentRow == endRow || stopAfter > 0 && written > stopAfter {
				return rows, totalRows, totalColumns, nil
			}
			if err := skip(); err != nil {
				return nil, 0, 0, err
			}
		}
	}
}

func decodeSpreadsheetRow(decoder *xml.Decoder, start xml.StartElement, rowNumber int) (spreadsheetRow, error) {
	row := spreadsheetRow{Number: rowNumber}
	for {
		token, err := decoder.Token()
		if err != nil {
			return row, err
		}
		switch typed := token.(type) {
		case xml.StartElement:
			if typed.Name.Local == "c" {
				cell, err := decodeSpreadsheetCell(decoder, typed)
				if err != nil {
					return row, err
				}
				if !cell.empty() {
					row.Cells = append(row.Cells, cell)
				}
			}
		case xml.EndElement:
			if typed.Name.Local == start.Name.Local {
				return row, nil
			}
		}
	}
}

func decodeSpreadsheetCell(decoder *xml.Decoder, start xml.StartElement) (spreadsheetCell, error) {
	cell := spreadsheetCell{Reference: xmlAttribute(start, "r")}
	cellType := xmlAttribute(start, "t")
	for {
		token, err := decoder.Token()
		if err != nil {
			return cell, err
		}
		switch typed := token.(type) {
		case xml.StartElement:
			switch typed.Name.Local {
			case "v":
				if err := decoder.DecodeElement(&cell.Value, &typed); err != nil {
					return cell, err
				}
			case "f":
				if err := decoder.DecodeElement(&cell.Formula, &typed); err != nil {
					return cell, err
				}
			case "is":
				value, err := collectElementText(decoder, typed)
				if err != nil {
					return cell, err
				}
				cell.Value = value
			}
		case xml.EndElement:
			if typed.Name.Local == start.Name.Local {
				cell.Value = spreadsheetValue(cell.Value, cellType)
				cell.shared = cellType == "s"
				return cell, nil
			}
		}
	}
}

func spreadsheetValue(value, cellType string) string {
	value = strings.TrimSpace(value)
	switch cellType {
	case "b":
		if value == "1" {
			return "TRUE"
		}
		if value == "0" {
			return "FALSE"
		}
	}
	return value
}

func collectElementText(decoder *xml.Decoder, start xml.StartElement) (string, error) {
	var output strings.Builder
	depth := 1
	for depth > 0 {
		token, err := decoder.Token()
		if err != nil {
			return "", err
		}
		switch typed := token.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth > 1 {
				output.Write([]byte(typed))
			}
		}
	}
	return output.String(), nil
}
