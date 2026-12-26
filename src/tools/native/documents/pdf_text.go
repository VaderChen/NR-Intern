package documents

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

const (
	maxPDFFormDepth  = 8
	maxPDFPageForms  = 2_000
	maxPDFSavedState = 1_000
	maxPDFFormText   = 8 * 1024 * 1024
)

// 與上一段文字的距離，以字級為單位；依 262 份 PDF 與 macOS PDFKit 的斷字結果調整。
const (
	pdfLineShift   = 0.4  // 垂直移動超過這個距離視為換行；上下標不會換行。
	pdfWordGap     = 0.15 // 水平間隔超過這個距離視為空格。
	pdfWideWordGap = 0.5  // 中日文字之間常調整字距，需要較大的間隔。
	pdfColumnGap   = 1.5  // 更大的間隔視為表格欄位，以 Tab 分隔。
)

// pdfFonts 保存一份 PDF 已解析的字型。
//
// 不使用函式庫的 GetPlainText：它每次切換字型都重新解析整份字元對照表，依名稱共用字型，略過
// 表單物件，而且每個文字區塊都換行。字型名稱只在同一組資源內有意義，合併過的 PDF 常以同一個
// 名稱代表不同字型；pdf_pages 合併或擷取的頁面則全部放在表單物件裡。
type pdfFonts map[string]*pdfFont

// font 以字型字典的內容識別字型；字典引用的物件在同一份檔案內不會改變。
func (f pdfFonts) font(resources pdf.Value, name string) *pdfFont {
	dictionary := resources.Key("Font").Key(name)
	if dictionary.Kind() != pdf.Dict {
		return plainPDFFont
	}
	key := dictionary.String()
	font, found := f[key]
	if !found {
		font = newPDFFont(dictionary)
		f[key] = font
	}
	return font
}

type pdfMatrix [6]float64

func (m pdfMatrix) multiply(n pdfMatrix) pdfMatrix {
	return pdfMatrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func pdfMatrixOf(value func(int) pdf.Value) pdfMatrix {
	matrix := pdfMatrix{}
	for index := range matrix {
		matrix[index] = value(index).Float64()
	}
	return matrix
}

type pdfTextState struct {
	page                         pdfMatrix
	font                         *pdfFont
	size, scale                  float64
	characterSpacing, wordSpaces float64
	leading                      float64
}

type pdfPageText struct {
	ctx    context.Context
	fonts  pdfFonts
	output bytes.Buffer
	forms  int
	// 上一段文字的結束位置、方向與字級，用來判斷換行與空白。
	endX, endY, directionX, directionY, height float64
}

func (f pdfFonts) pageText(ctx context.Context, page pdf.Page) (result string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result, err = "", fmt.Errorf("%v", recovered)
		}
	}()
	contents := page.V.Key("Contents")
	if contents.Kind() == pdf.Null {
		return "", nil
	}
	text := &pdfPageText{ctx: ctx, fonts: f}
	text.read(contents, page.Resources(), pdfTextState{page: pdfMatrix{1, 0, 0, 1, 0, 0}, font: plainPDFFont, scale: 1}, 0)
	return text.output.String(), ctx.Err()
}

func (p *pdfPageText) read(contents, resources pdf.Value, state pdfTextState, depth int) {
	names := map[string]*pdfFont{}
	saved := []pdfTextState{}
	line := pdfMatrix{1, 0, 0, 1, 0, 0}
	position := line
	nextLine := func(x, y float64) {
		line = pdfMatrix{1, 0, 0, 1, x, y}.multiply(line)
		position = line
	}
	show := func(raw string) {
		position = pdfMatrix{1, 0, 0, 1, p.show(raw, position, state), 0}.multiply(position)
	}
	pdf.Interpret(contents, func(stack *pdf.Stack, operator string) {
		arguments := make([]pdf.Value, stack.Len())
		for index := len(arguments) - 1; index >= 0; index-- {
			arguments[index] = stack.Pop()
		}
		argument := func(index int) pdf.Value {
			if index >= len(arguments) {
				panic(fmt.Sprintf("operator %s has %d operands", operator, len(arguments)))
			}
			return arguments[index]
		}
		switch operator {
		case "q":
			if len(saved) < maxPDFSavedState {
				saved = append(saved, state)
			}
		case "Q":
			if len(saved) > 0 {
				state, saved = saved[len(saved)-1], saved[:len(saved)-1]
			}
		case "cm":
			state.page = pdfMatrixOf(argument).multiply(state.page)
		case "BT":
			line = pdfMatrix{1, 0, 0, 1, 0, 0}
			position = line
		case "Tf":
			name := argument(0).Name()
			if _, found := names[name]; !found {
				names[name] = p.fonts.font(resources, name)
			}
			state.font, state.size = names[name], argument(1).Float64()
		case "Tc":
			state.characterSpacing = argument(0).Float64()
		case "Tw":
			state.wordSpaces = argument(0).Float64()
		case "Tz":
			state.scale = argument(0).Float64() / 100
		case "TL":
			state.leading = argument(0).Float64()
		case "Tm":
			line = pdfMatrixOf(argument)
			position = line
		case "Td":
			nextLine(argument(0).Float64(), argument(1).Float64())
		case "TD":
			state.leading = -argument(1).Float64()
			nextLine(argument(0).Float64(), argument(1).Float64())
		case "T*":
			nextLine(0, -state.leading)
		case "Tj":
			show(argument(0).RawString())
		case "'":
			nextLine(0, -state.leading)
			show(argument(0).RawString())
		case "\"":
			state.wordSpaces, state.characterSpacing = argument(0).Float64(), argument(1).Float64()
			nextLine(0, -state.leading)
			show(argument(2).RawString())
		case "TJ":
			parts := argument(0)
			for index := range parts.Len() {
				if part := parts.Index(index); part.Kind() == pdf.String {
					show(part.RawString())
				} else {
					position = pdfMatrix{1, 0, 0, 1, -part.Float64() / 1_000 * state.size * state.scale, 0}.multiply(position)
				}
			}
		case "Do":
			form := resources.Key("XObject").Key(argument(0).Name())
			if form.Key("Subtype").Name() != "Form" || depth >= maxPDFFormDepth || p.forms >= maxPDFPageForms || p.output.Len() > maxPDFFormText || p.ctx.Err() != nil {
				return
			}
			p.forms++
			inner := form.Key("Resources")
			if inner.Kind() != pdf.Dict {
				inner = resources
			}
			nested := state
			if matrix := form.Key("Matrix"); matrix.Len() == 6 {
				nested.page = pdfMatrixOf(matrix.Index).multiply(state.page)
			}
			p.read(form, inner, nested, depth+1)
		}
	})
}

// show 輸出一段文字，回傳文字座標上的前進距離。
func (p *pdfPageText) show(raw string, position pdfMatrix, state pdfTextState) float64 {
	count, width, spaces := state.font.measure(raw)
	advance := (width/1_000*state.size + float64(count)*state.characterSpacing + float64(spaces)*state.wordSpaces) * state.scale
	text := normalizePDFText(state.font.encoding.Decode(raw))
	if strings.TrimSpace(text) == "" {
		return advance // 只有空白時不輸出，由下一段文字的位置決定分隔。
	}
	matrix := position.multiply(state.page)
	directionX, directionY := matrix[0], matrix[1]
	length := math.Hypot(directionX, directionY)
	height := math.Abs(state.size) * math.Hypot(matrix[2], matrix[3])
	if length == 0 || height == 0 {
		return advance
	}
	directionX, directionY = directionX/length, directionY/length
	p.separate(text, matrix[4], matrix[5], directionX, directionY, height)
	p.output.WriteString(text)
	p.endX, p.endY = matrix[4]+directionX*advance*length, matrix[5]+directionY*advance*length
	p.directionX, p.directionY, p.height = directionX, directionY, height
	return advance
}

// separate 依新文字與上一段文字的相對位置補上換行、Tab 或空格。
func (p *pdfPageText) separate(text string, x, y, directionX, directionY, height float64) {
	if p.output.Len() == 0 {
		return
	}
	moveX, moveY := x-p.endX, y-p.endY
	along := moveX*directionX + moveY*directionY
	across := math.Abs(moveY*directionX - moveX*directionY)
	size := math.Max(height, p.height)
	turned := directionX*p.directionX+directionY*p.directionY < 0.9
	if turned || across > pdfLineShift*size {
		p.output.Truncate(len(bytes.TrimRight(p.output.Bytes(), " \t")))
		p.output.WriteByte('\n')
		return
	}
	previous, _ := utf8.DecodeLastRune(p.output.Bytes())
	next, _ := utf8.DecodeRuneInString(text)
	if unicode.IsSpace(previous) || unicode.IsSpace(next) {
		return
	}
	gap := pdfWordGap
	if previous >= 0x2E80 && next >= 0x2E80 {
		gap = pdfWideWordGap
	}
	switch {
	case along > pdfColumnGap*size:
		p.output.WriteByte('\t')
	case along > gap*size || along < -size:
		p.output.WriteByte(' ')
	}
}
