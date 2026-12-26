package documents

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

func inspectDOCX(ctx context.Context, filePath string, base documentInspection) (documentInspection, error) {
	archive, err := openOfficeArchive(filePath)
	if err != nil {
		return documentInspection{}, err
	}
	defer archive.Close()
	sections := docxSections(archive)
	body, err := archive.stream("word/document.xml")
	if err != nil {
		return documentInspection{}, err
	}
	_, count, err := extractWordParagraphs(ctx, body, 1, 0)
	_ = body.Close()
	if err != nil {
		return documentInspection{}, fmt.Errorf("inspect DOCX body: %w", err)
	}
	base.ParagraphCount = count
	base.Metadata = officeMetadata(archive)
	base.Sections = make([]documentSection, 0, len(sections))
	for index, section := range sections {
		base.Sections = append(base.Sections, documentSection{Name: section.name, Kind: section.kind, Index: index + 1})
	}
	return base, nil
}

func readDOCX(ctx context.Context, filePath string, options readOptions) (documentReadResult, error) {
	archive, err := openOfficeArchive(filePath)
	if err != nil {
		return documentReadResult{}, err
	}
	defer archive.Close()
	sections := docxSections(archive)
	requested := strings.ToLower(strings.TrimSpace(options.Section))
	if requested == "" {
		requested = "body"
	}
	selected := docxSection{}
	for _, section := range sections {
		if strings.EqualFold(section.name, requested) || strings.EqualFold(section.part, requested) {
			selected = section
			break
		}
	}
	if selected.part == "" {
		names := make([]string, 0, len(sections))
		for _, section := range sections {
			names = append(names, section.name)
		}
		return documentReadResult{}, fmt.Errorf("DOCX section %q not found; available sections: %s", options.Section, strings.Join(names, ", "))
	}
	start := options.StartParagraph
	end := options.EndParagraph
	if end == 0 {
		end = start + 199
	}
	part, err := archive.stream(selected.part)
	if err != nil {
		return documentReadResult{}, err
	}
	paragraphs, count, err := extractWordParagraphs(ctx, part, start, end)
	_ = part.Close()
	if err != nil {
		return documentReadResult{}, fmt.Errorf("read DOCX section %s: %w", selected.name, err)
	}
	if count == 0 {
		return documentReadResult{
			Format:  string(formatDOCX),
			Content: fmt.Sprintf("[Word section: %s]\n[no extractable text]\n", selected.name),
			Details: map[string]any{"section": selected.name, "paragraph_count": 0},
		}, nil
	}
	if start > count {
		return documentReadResult{}, fmt.Errorf("start_paragraph %d exceeds section paragraph count %d", start, count)
	}
	if end < start {
		return documentReadResult{}, fmt.Errorf("end_paragraph must be greater than or equal to start_paragraph")
	}
	if end > count {
		end = count
	}
	var output strings.Builder
	output.WriteString(fmt.Sprintf("[Word section: %s; paragraphs %d-%d/%d]\n", selected.name, start, end, count))
	for index, paragraph := range paragraphs {
		output.WriteString(fmt.Sprintf("P%d: %s\n", start+index, paragraph))
	}
	return documentReadResult{
		Format:  string(formatDOCX),
		Content: output.String(),
		Details: map[string]any{
			"section":         selected.name,
			"paragraph_count": count,
			"start_paragraph": start,
			"end_paragraph":   end,
		},
	}, nil
}

type docxSection struct {
	name string
	kind string
	part string
}

func docxSections(archive *officeArchive) []docxSection {
	sections := []docxSection{{name: "body", kind: "document", part: "word/document.xml"}}
	groups := []struct {
		prefix string
		kind   string
	}{
		{prefix: "word/header", kind: "header"},
		{prefix: "word/footer", kind: "footer"},
	}
	for _, group := range groups {
		for _, name := range archive.names(group.prefix) {
			if path.Ext(name) != ".xml" {
				continue
			}
			sections = append(sections, docxSection{name: strings.TrimSuffix(path.Base(name), ".xml"), kind: group.kind, part: name})
		}
	}
	for _, item := range []docxSection{
		{name: "footnotes", kind: "notes", part: "word/footnotes.xml"},
		{name: "endnotes", kind: "notes", part: "word/endnotes.xml"},
		{name: "comments", kind: "comments", part: "word/comments.xml"},
	} {
		if archive.has(item.part) {
			sections = append(sections, item)
		}
	}
	sort.SliceStable(sections[1:], func(i, j int) bool { return sections[i+1].name < sections[j+1].name })
	return sections
}

// wordProperties 是緊接在各元素開頭之後、不含文字的格式設定。段落的 pPr 含有樣式名稱，不能跳過。
var wordProperties = map[string]string{"r": "rPr", "tc": "tcPr", "tr": "trPr", "tbl": "tblPr"}

// extractWordParagraphs 回傳第 first 到 last 段（從 1 起算）以及總段數；範圍外的段落只計數。
func extractWordParagraphs(ctx context.Context, part *limitedPart, first, last int) (result []string, count int, err error) {
	decoder := newPartStream(ctx, part)
	add := func(paragraph string) {
		count++
		if count >= first && count <= last {
			result = append(result, paragraph)
		}
	}
	var paragraph strings.Builder
	paragraphStyle := ""
	inParagraph := false
	inCell := false
	cellParagraphs := []string{}
	rowCells := []string{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		switch typed := token.(type) {
		case xml.StartElement:
			// 格式設定通常占檔案的大部分，但不含文字。
			if properties := wordProperties[typed.Name.Local]; properties != "" {
				if err := decoder.skipElements(properties, nil); err != nil {
					return nil, 0, err
				}
			}
			switch typed.Name.Local {
			case "p":
				inParagraph = true
				paragraph.Reset()
				paragraphStyle = ""
			case "pStyle":
				if inParagraph {
					paragraphStyle = xmlAttribute(typed, "val")
				}
			case "tc":
				inCell = true
				cellParagraphs = nil
			case "tr":
				rowCells = nil
			case "t", "delText", "instrText":
				if !inParagraph {
					continue
				}
				var value string
				if err := decoder.DecodeElement(&value, &typed); err != nil {
					return nil, 0, err
				}
				paragraph.WriteString(value)
			case "tab":
				if inParagraph {
					paragraph.WriteByte('\t')
				}
			case "br", "cr":
				if inParagraph {
					paragraph.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch typed.Name.Local {
			case "p":
				value := strings.TrimSpace(paragraph.String())
				if value != "" {
					if paragraphStyle != "" {
						value = "[" + paragraphStyle + "] " + value
					}
					if inCell {
						cellParagraphs = append(cellParagraphs, value)
					} else {
						add(value)
					}
				}
				inParagraph = false
			case "tc":
				rowCells = append(rowCells, strings.Join(cellParagraphs, " / "))
				inCell = false
			case "tr":
				if value := strings.TrimSpace(strings.Join(rowCells, "\t")); value != "" {
					add(value)
				}
			}
		}
	}
	return result, count, nil
}

func xmlAttribute(element xml.StartElement, localName string) string {
	for _, attribute := range element.Attr {
		if attribute.Name.Local == localName {
			return attribute.Value
		}
	}
	return ""
}

func xmlRelationshipID(element xml.StartElement) string {
	fallback := ""
	for _, attribute := range element.Attr {
		if attribute.Name.Local != "id" {
			continue
		}
		fallback = attribute.Value
		if attribute.Name.Space != "" {
			return attribute.Value
		}
	}
	return fallback
}
