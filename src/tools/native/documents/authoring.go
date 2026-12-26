package documents

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"AgenticService/src/tools"
	"AgenticService/src/tools/native/internal/toolutil"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const defaultMaxAuthoredDocumentBytes = int64(128 * 1024 * 1024)

type CreateTool struct {
	MaxInputBytes    int
	MaxDocumentBytes int64
}

type EditTool struct {
	MaxInputBytes    int
	MaxDocumentBytes int64
}

type documentCreateRequest struct {
	Path         string                   `json:"path"`
	Format       string                   `json:"format"`
	TemplatePath string                   `json:"template_path"`
	Title        string                   `json:"title"`
	Subject      string                   `json:"subject"`
	Author       string                   `json:"author"`
	Overwrite    bool                     `json:"overwrite"`
	CreateParent bool                     `json:"create_parent"`
	FontPath     string                   `json:"font_path"`
	Blocks       []documentBlock          `json:"blocks"`
	Sheets       []spreadsheetSheet       `json:"sheets"`
	Slides       []presentationSlideInput `json:"slides"`
	Replacements []textReplacement        `json:"replacements"`
	CellUpdates  []cellUpdate             `json:"cell_updates"`
	Annotations  []pdfAnnotation          `json:"annotations"`
}

type documentEditRequest struct {
	Path         string            `json:"path"`
	OutputPath   string            `json:"output_path"`
	Overwrite    bool              `json:"overwrite"`
	CreateParent bool              `json:"create_parent"`
	FontPath     string            `json:"font_path"`
	Replacements []textReplacement `json:"replacements"`
	CellUpdates  []cellUpdate      `json:"cell_updates"`
	Annotations  []pdfAnnotation   `json:"annotations"`
}

type documentBlock struct {
	Type  string     `json:"type"`
	Text  string     `json:"text"`
	Level int        `json:"level"`
	Rows  [][]string `json:"rows"`
}

type spreadsheetSheet struct {
	Name         string             `json:"name"`
	Rows         [][]any            `json:"rows"`
	Formulas     map[string]string  `json:"formulas"`
	ColumnWidths map[string]float64 `json:"column_widths"`
	HeaderRows   int                `json:"header_rows"`
	FreezeRows   int                `json:"freeze_rows"`
	AutoFilter   bool               `json:"auto_filter"`
}

type presentationSlideInput struct {
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle"`
	Body     string   `json:"body"`
	Bullets  []string `json:"bullets"`
}

type textReplacement struct {
	OldText              string `json:"old_text"`
	NewText              string `json:"new_text"`
	ReplaceAll           bool   `json:"replace_all"`
	ExpectedReplacements int    `json:"expected_replacements"`
}

type cellUpdate struct {
	Sheet   string `json:"sheet"`
	Cell    string `json:"cell"`
	Value   any    `json:"value"`
	Formula string `json:"formula"`
	// Rows 是「整張表」的寫法被放進 cell_updates 時的容納欄位。
	// 實測模型送過 {"sheet":"設備","rows":[[...],[...]]}——那是 sheets 的形狀，
	// 內容完全正確，只是放錯欄位。認得就好，不必讓它重試。
	Rows [][]any `json:"rows"`
	// Row 與 Column 是 1 起算的數字定址，作為 cell 的替代寫法。
	// 模型不一定會用 A1 標記法（實測看過自創的 "sheet0/1/1"），與其猜字串格式，
	// 不如在 schema 裡直接提供數字欄位讓它挑。
	Row    int `json:"row"`
	Column int `json:"column"`
}

type pdfAnnotation struct {
	Page      int     `json:"page"`
	Type      string  `json:"type"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Width     float64 `json:"width"`
	Height    float64 `json:"height"`
	X2        float64 `json:"x2"`
	Y2        float64 `json:"y2"`
	Text      string  `json:"text"`
	Color     string  `json:"color"`
	LineWidth float64 `json:"line_width"`
	FontSize  float64 `json:"font_size"`
}

type authoredDocument struct {
	Data    []byte
	Details map[string]any
}

func NewCreateTool(maxInputBytes int, maxDocumentBytes int64) *CreateTool {
	return &CreateTool{MaxInputBytes: normalizedAuthoringInputLimit(maxInputBytes), MaxDocumentBytes: normalizedAuthoredDocumentLimit(maxDocumentBytes)}
}

func NewEditTool(maxInputBytes int, maxDocumentBytes int64) *EditTool {
	return &EditTool{MaxInputBytes: normalizedAuthoringInputLimit(maxInputBytes), MaxDocumentBytes: normalizedAuthoredDocumentLimit(maxDocumentBytes)}
}

func (t *CreateTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:               "document_create",
		Label:              "建立本地文件（Word／Excel／PowerPoint／PDF／Markdown／CSV／HTML／純文字）",
		Version:            "1.0.0",
		Category:           "documents",
		Description:        "在 Project／Session Sandbox 內以結構化內容建立本地文件：Word（DOCX）、Excel（XLSX）、PowerPoint（PPTX）、PDF、Markdown（MD）、純文字（TXT）、CSV 與 HTML 文字報告。HTML 模式會跳脫文字中的標籤，不支援以 blocks 注入可執行原始碼；製作網頁、互動遊戲或 HTML/CSS/JavaScript 請改用 file_write 的 content 原樣寫入。使用者說「做一份 Word」「轉成 Excel」「產生簡報」「寫成 Markdown 報告」「輸出 CSV」時使用本工具。內容結構：DOCX／PDF／MD／TXT／HTML 用 blocks（heading／paragraph／bullet／numbered／table／page_break）；XLSX 用 sheets（每張表給 name 與 rows），CSV 用同樣的 sheets 但只能一張表；只給 cell_updates（sheet／cell／value）時會自動組成工作表。template_path 可保留既有 Office／PDF 文件樣式，再以 replacements、cell_updates 或 annotations 填入內容。預設不覆寫既有檔案；Unicode PDF 會優先使用指定字型，否則自動探索完整覆蓋的系統字型。",
		Platforms:          []string{"darwin", "linux", "windows"},
		Capabilities:       []string{"document-create", "template-preservation", "automatic-font-discovery", "glyph-coverage", "docx", "xlsx", "pptx", "pdf", "markdown", "csv", "html", "plain-text", "workspace-sandbox", "workspace-contained", "atomic-write", "atomic-replace", "bounded-input"},
		RequiresPermission: true,
		InputSchema:        documentCreateSchema(),
	}
}

func (t *EditTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:               "document_edit",
		Label:              "編輯辦公文件",
		Version:            "1.0.0",
		Category:           "documents",
		Description:        "保留來源文件，將局部編輯結果另存到 output_path。Word（DOCX）與 PowerPoint（PPTX）使用 replacements 精確替換文字；Excel（XLSX）使用 cell_updates 更新儲存格，也可 replacements；PDF 使用 annotations 疊加文字、線段或方框，Unicode 標註可自動探索完整覆蓋的系統 TTF。",
		Platforms:          []string{"darwin", "linux", "windows"},
		Capabilities:       []string{"document-edit", "exact-replace", "spreadsheet-cell-update", "pdf-annotation", "automatic-font-discovery", "glyph-coverage", "docx", "xlsx", "pptx", "pdf", "workspace-sandbox", "workspace-contained", "atomic-write", "atomic-replace"},
		RequiresPermission: true,
		InputSchema:        documentEditSchema(),
	}
}

func (t *CreateTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	if err := ctx.Err(); err != nil {
		return domain.ToolExecution{}, err
	}
	var request documentCreateRequest
	arguments, err := dropUnusedBlockRows(invocation.Call.Arguments)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	if err := decodeAuthoringArguments(arguments, t.MaxInputBytes, &request); err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	roots := invocation.SandboxRoots()
	outputPath, err := resolveAuthoringOutput(roots, request.Path, request.CreateParent)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	format, err := requestedDocumentFormat(request.Format, outputPath)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	fontPath, err := resolveOptionalFont(roots, request.FontPath)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	var authored authoredDocument
	if strings.TrimSpace(request.TemplatePath) != "" && textDocumentFormat(format) {
		// 讓錯誤講清楚為什麼不行。沒有這一段會落到 detectDocumentFormat，
		// 回一句「unsupported office document」，模型只會換個範本再試一次。
		return documentFailure(invocation.Call, fmt.Sprintf("template_path 只適用於 Office 與 PDF 文件；.%s 是純文字格式，請直接用 blocks 或 sheets 提供內容", format)), nil
	}
	if strings.TrimSpace(request.TemplatePath) != "" {
		templatePath, resolveErr := resolveTemplatePath(roots, request.TemplatePath, format, t.MaxDocumentBytes)
		if resolveErr != nil {
			return documentFailure(invocation.Call, resolveErr.Error()), nil
		}
		fontPath, err = resolveAutomaticPDFFont(ctx, format, fontPath, annotationText(request.Annotations))
		if err == nil {
			authored, err = createFromTemplate(ctx, templatePath, format, request, fontPath)
		}
	} else {
		fontPath, err = resolveAutomaticPDFFont(ctx, format, fontPath, pdfRequestText(request))
		if err == nil {
			switch format {
			case formatDOCX:
				authored, err = createDOCX(ctx, request)
			case formatXLSX:
				authored, err = createXLSX(ctx, request)
			case formatPPTX:
				authored, err = createPPTX(ctx, request)
			case formatPDF:
				authored, err = createPDF(ctx, request, fontPath)
			case formatMarkdown:
				authored, err = createMarkdown(ctx, request)
			case formatText:
				authored, err = createPlainText(ctx, request)
			case formatCSV:
				authored, err = createCSV(ctx, request)
			case formatHTML:
				authored, err = createHTML(ctx, request)
			}
		}
	}
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	if int64(len(authored.Data)) > t.MaxDocumentBytes {
		return documentFailure(invocation.Call, fmt.Sprintf("generated document exceeds the %d byte safety limit", t.MaxDocumentBytes)), nil
	}
	mode := os.FileMode(0o640)
	if info, statErr := os.Stat(outputPath); statErr == nil {
		mode = info.Mode().Perm()
	}
	if err := toolutil.AtomicWriteFile(outputPath, authored.Data, mode, request.Overwrite, invocation.BeforeWrite); err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	displayPath := toolutil.DisplayPathInRoots(roots, outputPath)
	details := authored.Details
	if details == nil {
		details = map[string]any{}
	}
	details["path"] = displayPath
	details["format"] = string(format)
	details["bytes"] = len(authored.Data)
	details["sha256"] = fmt.Sprintf("%x", sha256.Sum256(authored.Data))
	details["overwrite"] = request.Overwrite
	details = toolutil.ProducedFiles(details, outputPath)
	return domain.ToolExecution{
		ToolCallID: invocation.Call.ID,
		ToolName:   invocation.Call.Name,
		Content:    fmt.Sprintf("created %s document at %s (%d bytes)", strings.ToUpper(string(format)), displayPath, len(authored.Data)),
		Details:    details,
	}, nil
}

func (t *EditTool) Execute(ctx context.Context, invocation tools.Invocation, _ ports.ToolUpdateSink) (domain.ToolExecution, error) {
	if err := ctx.Err(); err != nil {
		return domain.ToolExecution{}, err
	}
	var request documentEditRequest
	if err := decodeAuthoringArguments(invocation.Call.Arguments, t.MaxInputBytes, &request); err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	if strings.TrimSpace(request.Path) == "" || strings.TrimSpace(request.OutputPath) == "" {
		return documentFailure(invocation.Call, "path and output_path are required"), nil
	}
	roots := invocation.SandboxRoots()
	sourcePath, err := toolutil.ResolvePathInRoots(roots, request.Path, true)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	info, err := os.Stat(sourcePath)
	if err != nil || !info.Mode().IsRegular() {
		return documentFailure(invocation.Call, "path is not a regular file"), nil
	}
	if info.Size() > t.MaxDocumentBytes {
		return documentFailure(invocation.Call, fmt.Sprintf("document exceeds the %d byte safety limit", t.MaxDocumentBytes)), nil
	}
	outputPath, err := resolveAuthoringOutput(roots, request.OutputPath, request.CreateParent)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	if filepath.Clean(sourcePath) == filepath.Clean(outputPath) {
		return documentFailure(invocation.Call, "output_path must differ from path so the source document is preserved"), nil
	}
	format, err := detectDocumentFormat(sourcePath)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	if requested, detectErr := requestedDocumentFormat("", outputPath); detectErr != nil || requested != format {
		return documentFailure(invocation.Call, fmt.Sprintf("output_path extension must be .%s", format)), nil
	}
	fontPath, err := resolveOptionalFont(roots, request.FontPath)
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	var authored authoredDocument
	fontPath, err = resolveAutomaticPDFFont(ctx, format, fontPath, annotationText(request.Annotations))
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	switch format {
	case formatDOCX, formatPPTX, formatXLSX:
		authored, err = editOpenXML(ctx, sourcePath, format, request)
	case formatPDF:
		authored, err = editPDF(ctx, sourcePath, request, fontPath)
	}
	if err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	if int64(len(authored.Data)) > t.MaxDocumentBytes {
		return documentFailure(invocation.Call, fmt.Sprintf("edited document exceeds the %d byte safety limit", t.MaxDocumentBytes)), nil
	}
	mode := info.Mode().Perm()
	if outputInfo, statErr := os.Stat(outputPath); statErr == nil {
		mode = outputInfo.Mode().Perm()
	}
	if err := toolutil.AtomicWriteFile(outputPath, authored.Data, mode, request.Overwrite, invocation.BeforeWrite); err != nil {
		return documentFailure(invocation.Call, err.Error()), nil
	}
	displayPath := toolutil.DisplayPathInRoots(roots, outputPath)
	details := authored.Details
	if details == nil {
		details = map[string]any{}
	}
	details["path"] = displayPath
	details["source_path"] = toolutil.DisplayPathInRoots(roots, sourcePath)
	details["format"] = string(format)
	details["bytes"] = len(authored.Data)
	details["sha256"] = fmt.Sprintf("%x", sha256.Sum256(authored.Data))
	details = toolutil.ProducedFiles(details, outputPath)
	return domain.ToolExecution{
		ToolCallID: invocation.Call.ID,
		ToolName:   invocation.Call.Name,
		Content:    fmt.Sprintf("created edited %s copy at %s (%d bytes); source was preserved", strings.ToUpper(string(format)), displayPath, len(authored.Data)),
		Details:    details,
	}, nil
}

// dropUnusedBlockRows 處理標題與段落夾帶的 rows，這個欄位只有 table 會用到。
//
// 小型模型常替每個區塊都填 rows，格式又不對，整份文件因此建立失敗。內容已經在 text 裡就
// 直接忽略；text 沒有的內容不能默默丟掉，在寫檔前回報，讓模型改放到正確的區塊。
func dropUnusedBlockRows(arguments map[string]any) (map[string]any, error) {
	blocks, ok := arguments["blocks"].([]any)
	if !ok {
		return arguments, nil
	}
	var cleaned []any
	for index, value := range blocks {
		block, ok := value.(map[string]any)
		if !ok {
			continue
		}
		rows, present := block["rows"]
		kind, _ := block["type"].(string)
		kind = strings.ToLower(strings.TrimSpace(kind))
		if !present || kind == "" || kind == "table" {
			continue
		}
		text, _ := block["text"].(string)
		if !textContainsCells(text, rows) {
			return nil, fmt.Errorf("blocks[%d] 的 type 是 %s，rows 只有 table 會使用，而其中有 text 沒有的內容。文件尚未建立；"+
				`請把這些內容改成各自的 paragraph 或 bullet 區塊，要做成表格就另加 {"type":"table","rows":[["欄位","內容"],["A","1"]]}，並移除這裡的 rows`, index, kind)
		}
		if cleaned == nil {
			cleaned = slices.Clone(blocks)
		}
		copied := maps.Clone(block)
		delete(copied, "rows")
		cleaned[index] = copied
	}
	if cleaned == nil {
		return arguments, nil
	}
	result := maps.Clone(arguments)
	result["blocks"] = cleaned
	return result, nil
}

func textContainsCells(text string, value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case []any:
		for _, item := range typed {
			if !textContainsCells(text, item) {
				return false
			}
		}
		return true
	case map[string]any:
		for _, item := range typed {
			if !textContainsCells(text, item) {
				return false
			}
		}
		return true
	case string:
		return strings.Contains(text, strings.TrimSpace(typed))
	default:
		encoded, err := json.Marshal(typed)
		return err == nil && strings.Contains(text, string(encoded))
	}
}

func decodeAuthoringArguments(arguments map[string]any, maxBytes int, target any) error {
	data, err := json.Marshal(arguments)
	if err != nil {
		return fmt.Errorf("encode tool arguments: %w", err)
	}
	if len(data) > maxBytes {
		return fmt.Errorf("document input exceeds %d bytes", maxBytes)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return authoringDecodeError(err)
	}
	return nil
}

// authoringDecodeError 把 Go 的解碼錯誤翻成模型能照著修的說明。
//
// 原本直接回傳 "json: cannot unmarshal object into documentCreateRequest.blocks.0.rows.0
// of type []string"。實測模型讀完的結論是「document_create 不支援這種結構」，
// 於是整個放棄改用別的工具——它其實只要把那一列改成陣列就好。錯誤訊息要講的是
// 「這裡該長什麼樣」，不是「Go 的型別對不上」。
func authoringDecodeError(err error) error {
	var typeError *json.UnmarshalTypeError
	if !errors.As(err, &typeError) || typeError.Field == "" {
		return fmt.Errorf("invalid document input: %w", err)
	}
	field := typeError.Field
	if hint := authoringFieldHint(field); hint != "" {
		return fmt.Errorf("欄位 %s 的格式不對（收到 %s）。%s", field, typeError.Value, hint)
	}
	return fmt.Errorf("欄位 %s 的格式不對：收到 %s，需要 %s", field, typeError.Value, typeError.Type)
}

// authoringFieldHint 針對實際踩過的欄位給出可以照抄的正確寫法。
func authoringFieldHint(field string) string {
	switch {
	case field == "cell_updates":
		return `cell_updates 是陣列，不是字串；收到字串通常代表其中的 JSON 有語法錯誤。直接給陣列：` +
			`"cell_updates": [{"sheet":"明細","cell":"A1","value":"批號"}]。內容多時改用 sheets 與 rows，括號比較不容易寫錯。`
	case strings.Contains(field, ".rows"):
		return `表格的 rows 是「陣列的陣列」，每一列是一組儲存格：` +
			`"rows": [["批號","數量"],["A-001","264"]]。不要把一列寫成物件，也不要把整張表寫成單層陣列。`
	case strings.HasSuffix(field, ".level"):
		return `level 是 1 到 3 的數字，例如 "level": 2。`
	case strings.Contains(field, "blocks"):
		return `blocks 是區塊陣列，每個區塊給 type（heading／paragraph／bullet／numbered／table／page_break）；` +
			`heading 與段落用 text，table 用 rows。`
	case strings.Contains(field, "sheets"):
		return `sheets 是工作表陣列，每張表給 name 與 rows：` +
			`"sheets": [{"name":"明細","rows":[["批號","數量"],["A-001",264]]}]。`
	case strings.Contains(field, "slides"):
		return `slides 是投影片陣列，每張給 title，內容用 body 或 bullets。`
	default:
		return ""
	}
}

func resolveAuthoringOutput(roots []string, requested string, createParent bool) (string, error) {
	if strings.TrimSpace(requested) == "" {
		return "", fmt.Errorf("path is required")
	}
	outputPath, err := toolutil.ResolvePathInRoots(roots, requested, false)
	if err != nil {
		return "", err
	}
	if createParent {
		if err := os.MkdirAll(filepath.Dir(outputPath), 0o750); err != nil {
			return "", err
		}
	} else if err := toolutil.RequireParentDirectory(roots, outputPath); err != nil {
		return "", err
	}
	if info, statErr := os.Stat(outputPath); statErr == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("path is not a regular file")
	} else if statErr != nil && !os.IsNotExist(statErr) {
		return "", statErr
	}
	return outputPath, nil
}

func requestedDocumentFormat(requested, outputPath string) (documentFormat, error) {
	requested = strings.ToLower(strings.TrimSpace(requested))
	extension := strings.TrimPrefix(strings.ToLower(filepath.Ext(outputPath)), ".")
	if requested == "" {
		requested = extension
	}
	// markdown 與 htm 是同一種格式的常見寫法，接受它們比要求模型記住哪個能用實在。
	switch requested {
	case "markdown":
		requested = string(formatMarkdown)
	case "htm":
		requested = string(formatHTML)
	case "text":
		requested = string(formatText)
	}
	format := documentFormat(requested)
	switch format {
	case formatDOCX, formatXLSX, formatPPTX, formatPDF, formatMarkdown, formatText, formatCSV, formatHTML:
	default:
		return "", fmt.Errorf("format must be docx, xlsx, pptx, pdf, md, txt, csv or html")
	}
	if !extensionMatchesFormat(extension, format) {
		return "", fmt.Errorf("path extension must be .%s", format)
	}
	return format, nil
}

// extensionMatchesFormat 允許同一格式的常見副檔名。
func extensionMatchesFormat(extension string, format documentFormat) bool {
	if extension == string(format) {
		return true
	}
	switch format {
	case formatMarkdown:
		return extension == "markdown"
	case formatHTML:
		return extension == "htm"
	default:
		return false
	}
}

func resolveOptionalFont(roots []string, requested string) (string, error) {
	if strings.TrimSpace(requested) == "" {
		return "", nil
	}
	fontPath, err := toolutil.ResolvePathInRoots(roots, requested, true)
	if err != nil {
		return "", fmt.Errorf("resolve font_path: %w", err)
	}
	info, err := os.Stat(fontPath)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("font_path is not a regular file")
	}
	if info.Size() > 32*1024*1024 {
		return "", fmt.Errorf("font_path exceeds the 32 MB safety limit")
	}
	if !strings.EqualFold(filepath.Ext(fontPath), ".ttf") {
		return "", fmt.Errorf("font_path must point to a TrueType .ttf file")
	}
	return fontPath, nil
}

func normalizedAuthoringInputLimit(value int) int {
	if value <= 0 {
		return 8 * 1024 * 1024
	}
	return value
}

func normalizedAuthoredDocumentLimit(value int64) int64 {
	if value <= 0 {
		return defaultMaxAuthoredDocumentBytes
	}
	return value
}

func documentCreateSchema() map[string]any {
	block := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"type":  map[string]any{"type": "string", "enum": []string{"heading", "paragraph", "bullet", "numbered", "table", "page_break"}},
			"text":  map[string]any{"type": "string", "description": "文件顯示文字，不是原始碼插槽；HTML 模式會跳脫標籤，需要可執行網頁請使用 file_write"},
			"level": map[string]any{"type": "integer", "minimum": 1, "maximum": 3},
			"rows":  map[string]any{"type": "array", "description": "只有 type 為 table 時填寫，每一列是一個字串陣列；其他區塊不要填", "items": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		},
		"required": []string{"type"},
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":          map[string]any{"type": "string", "description": "輸出檔路徑，副檔名須與 format 一致"},
			"format":        map[string]any{"type": "string", "enum": []string{"docx", "xlsx", "pptx", "pdf", "md", "txt", "csv", "html"}, "description": "省略時由 path 副檔名判斷；html 是結構化文字報告，互動網頁使用 file_write"},
			"template_path": map[string]any{"type": "string", "description": "可選的同格式來源範本；DOCX/PPTX 用 replacements、XLSX 用 cell_updates、PDF 用 annotations 填入，未提供操作時原樣複製"},
			"title":         map[string]any{"type": "string"},
			"subject":       map[string]any{"type": "string"},
			"author":        map[string]any{"type": "string"},
			"overwrite":     map[string]any{"type": "boolean", "default": false},
			"create_parent": map[string]any{"type": "boolean", "default": false},
			"font_path":     map[string]any{"type": "string", "description": "PDF Unicode 文字使用的 Sandbox 內 TTF 字型"},
			"blocks":        map[string]any{"type": "array", "items": block, "description": "DOCX/PDF/MD/TXT/HTML 結構化文字區塊；HTML 會跳脫 text 與 rows，不會執行其中的標籤或程式碼"},
			"sheets": map[string]any{"type": "array", "items": map[string]any{
				"type": "object", "required": []string{"name", "rows"}, "properties": map[string]any{
					"name":          map[string]any{"type": "string"},
					"rows":          map[string]any{"type": "array", "items": map[string]any{"type": "array"}},
					"formulas":      map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
					"column_widths": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "number"}},
					"header_rows":   map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
					"freeze_rows":   map[string]any{"type": "integer", "minimum": 0, "maximum": 1000000},
					"auto_filter":   map[string]any{"type": "boolean"},
				}}, "description": "XLSX 工作表；CSV 只取第一張表的 rows"},
			"slides": map[string]any{"type": "array", "items": map[string]any{
				"type": "object", "properties": map[string]any{
					"title": map[string]any{"type": "string"}, "subtitle": map[string]any{"type": "string"},
					"body": map[string]any{"type": "string"}, "bullets": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				}}, "description": "PPTX 投影片"},
			"replacements": replacementSchema(),
			"cell_updates": cellUpdateSchema(),
			"annotations":  annotationSchema(),
		},
		"required": []string{"path"},
	}
}

func documentEditSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":          map[string]any{"type": "string", "description": "既有來源文件"},
			"output_path":   map[string]any{"type": "string", "description": "另存新檔路徑，格式須與來源相同"},
			"overwrite":     map[string]any{"type": "boolean", "default": false},
			"create_parent": map[string]any{"type": "boolean", "default": false},
			"font_path":     map[string]any{"type": "string", "description": "PDF 文字標註使用的 Sandbox 內 TTF 字型"},
			"replacements":  replacementSchema(),
			"cell_updates":  cellUpdateSchema(),
			"annotations":   annotationSchema(),
		},
		"required": []string{"path", "output_path"},
	}
}

func replacementSchema() map[string]any {
	return map[string]any{
		"type": "array",
		"items": map[string]any{
			"type": "object", "required": []string{"old_text", "new_text"}, "properties": map[string]any{
				"old_text": map[string]any{"type": "string", "minLength": 1}, "new_text": map[string]any{"type": "string"},
				"replace_all":           map[string]any{"type": "boolean", "default": false},
				"expected_replacements": map[string]any{"type": "integer", "minimum": 1, "maximum": 10000},
			},
		},
	}
}

func cellUpdateSchema() map[string]any {
	return map[string]any{
		"type": "array",
		"items": map[string]any{
			"type": "object", "required": []string{"sheet"}, "properties": map[string]any{
				"sheet":  map[string]any{"type": "string", "description": "工作表名稱"},
				"cell":   map[string]any{"type": "string", "description": "儲存格參照，A1 或 Sheet1!A1；也可改用 row 與 column"},
				"rows":   map[string]any{"type": "array", "items": map[string]any{"type": "array"}, "description": "整張表的列陣列，等同 sheets[].rows"},
				"row":    map[string]any{"type": "integer", "minimum": 1, "description": "1 起算的列號，cell 的替代寫法"},
				"column": map[string]any{"type": "integer", "minimum": 1, "description": "1 起算的欄號，cell 的替代寫法"},
				"value":  map[string]any{}, "formula": map[string]any{"type": "string"},
			},
		},
	}
}

func annotationSchema() map[string]any {
	return map[string]any{
		"type": "array",
		"items": map[string]any{
			"type": "object", "required": []string{"page", "type", "x", "y"}, "properties": map[string]any{
				"page": map[string]any{"type": "integer", "minimum": 1}, "type": map[string]any{"type": "string", "enum": []string{"text", "line", "rectangle"}},
				"x": map[string]any{"type": "number", "minimum": 0}, "y": map[string]any{"type": "number", "minimum": 0},
				"width": map[string]any{"type": "number", "minimum": 0}, "height": map[string]any{"type": "number", "minimum": 0},
				"x2": map[string]any{"type": "number", "minimum": 0}, "y2": map[string]any{"type": "number", "minimum": 0},
				"text": map[string]any{"type": "string"}, "color": map[string]any{"type": "string", "description": "#RRGGBB"},
				"line_width": map[string]any{"type": "number", "minimum": 0.1, "maximum": 72}, "font_size": map[string]any{"type": "number", "minimum": 4, "maximum": 144},
			},
		},
	}
}
