package openaicompat

import (
	"AgenticService/src/domain"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// PDF 與圖片走同一條路徑，只有內容區塊的格式不同；以下除非特別註明，「圖片」也包含 PDF。
//
// 訊息的編碼只放圖片代號，送出前才在請求本文換成 base64。代號就是內容雜湊，因此訊息的比對與沿用、
// Claude 的前綴摘要都不必接觸圖片本身，兩步之間也不必把圖片留在記憶體。
const imageMarker = "nr-image:"

// toolImagesText 用在工具結果之後附上圖片的訊息。Chat Completions 的工具結果只能放文字，三種協定採相同寫法。
const (
	toolImagesText = "（以上工具結果附帶的圖片，非使用者輸入。）"
	toolPDFsText   = "（以上工具結果附帶的內容，非使用者輸入。）"
)

func toolContentText(images []domain.ImageRef) string {
	if slices.ContainsFunc(images, domain.ImageRef.PDF) {
		return toolPDFsText
	}
	return toolImagesText
}

func imageData(image domain.ImageRef) string { return imageMarker + image.ID }

func imageURL(image domain.ImageRef) string {
	return "data:" + image.MediaType + ";base64," + imageData(image)
}

type chatImagePart struct {
	Type     string       `json:"type"`
	ImageURL chatImageURL `json:"image_url"`
}

type chatImageURL struct {
	URL string `json:"url"`
}

// chatFilePart 是 Chat Completions 的檔案內容，只接受 PDF。
type chatFilePart struct {
	Type string   `json:"type"`
	File chatFile `json:"file"`
}

type chatFile struct {
	Filename string `json:"filename"`
	FileData string `json:"file_data"`
}

type claudeImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

// encodeChatMessage 把圖片放在文字之前；沒有圖片時內容維持單純的字串。
func encodeChatMessage(message *chatMessage) ([]byte, error) {
	if len(message.images) == 0 {
		return encodeItem(message)
	}
	parts := make([]any, 0, len(message.images)+1)
	for _, image := range message.images {
		if image.PDF() {
			parts = append(parts, chatFilePart{Type: "file", File: chatFile{Filename: image.Name, FileData: imageURL(image)}})
			continue
		}
		parts = append(parts, chatImagePart{Type: "image_url", ImageURL: chatImageURL{URL: imageURL(image)}})
	}
	text, _ := message.Content.(string)
	value := *message
	value.Content = append(parts, chatContentPart{Type: "text", Text: text})
	return encodeItem(&value)
}

// claudeContent 以 document 區塊送出 PDF；title 讓模型能對照附件清單。
func claudeContent(image domain.ImageRef) claudeBlock {
	source := &claudeImageSource{Type: "base64", MediaType: image.MediaType, Data: imageData(image)}
	if image.PDF() {
		return claudeBlock{Type: "document", Source: source, Title: image.Name}
	}
	return claudeBlock{Type: "image", Source: source}
}

func codexContent(image domain.ImageRef) codexContentPart {
	if image.PDF() {
		return codexContentPart{Type: "input_file", Filename: image.Name, FileData: imageURL(image)}
	}
	return codexContentPart{Type: "input_image", ImageURL: imageURL(image)}
}

// imageShape 讓請求結構摘要看得出哪些訊息帶有圖片。
func imageShape(count int) string {
	if count == 0 {
		return ""
	}
	return fmt.Sprintf("/img:%d", count)
}

// unreadableImageError 代表歷史中的圖片已無法讀取。
type unreadableImageError struct {
	id    string
	cause error
}

func (e *unreadableImageError) Error() string {
	return fmt.Sprintf("read image %s: %v", e.id, e.cause)
}
func (e *unreadableImageError) Unwrap() error { return e.cause }

// bodyImage 是請求本文中的一張圖片，位於 parts[before] 之前。
type bodyImage struct {
	before int
	id     string
	open   func() (io.ReadCloser, error)
}

// embedImages 把請求本文中的圖片代號換成內容。內容在送出時才逐塊讀取並轉為 base64：
// 二十張截圖合計數十 MB，而且每一步都要重送，不能整份放在記憶體。
func (b *requestBody) embedImages(ctx context.Context, request domain.ModelRequest) {
	images := map[string]domain.ImageRef{}
	for _, message := range request.History {
		for _, image := range message.Images {
			images[image.ID] = image
		}
	}
	if len(images) == 0 {
		return
	}
	value := *b
	value.parts, value.size = make([][]byte, 0, len(b.parts)+2*len(images)), 0
	for _, part := range b.parts {
		for from := 0; ; {
			at := bytes.Index(part[from:], []byte(imageMarker))
			if at < 0 {
				break
			}
			at += from
			from = at + len(imageMarker)
			id, _, closed := bytes.Cut(part[from:min(len(part), from+maxImageID)], []byte(`"`))
			image, known := images[string(id)]
			if !closed || !known {
				continue // 使用者文字剛好含有相同的字樣。
			}
			value.add(part[:at])
			value.images = append(value.images, bodyImage{
				before: len(value.parts), id: image.ID,
				open: func() (io.ReadCloser, error) { return request.OpenImage(ctx, image) },
			})
			value.size += int64(base64.StdEncoding.EncodedLen(int(image.Size)))
			part, from = part[from+len(id):], 0
		}
		value.add(part)
	}
	*b = value
}

// imageEncoder 把一張圖片逐塊轉為 base64。
type imageEncoder struct {
	file io.ReadCloser
	// raw 的長度是 3 的倍數，只有最後一塊需要補位。
	raw, encoded, pending []byte
	last                  bool
}

const imageChunk = 24 << 10

func (e *imageEncoder) read(image bodyImage, target []byte) (int, error) {
	if len(e.pending) == 0 {
		if e.last {
			e.last = false
			return 0, cmp.Or(e.close(), io.EOF)
		}
		if err := e.next(image); err != nil {
			return 0, &unreadableImageError{id: image.id, cause: err}
		}
	}
	count := copy(target, e.pending)
	e.pending = e.pending[count:]
	return count, nil
}

func (e *imageEncoder) next(image bodyImage) (err error) {
	if e.file == nil {
		if e.file, err = image.open(); err != nil {
			e.file = nil
			return err
		}
	}
	if e.raw == nil {
		e.raw = make([]byte, imageChunk)
	}
	count, err := io.ReadFull(e.file, e.raw)
	if e.last = err == io.EOF || err == io.ErrUnexpectedEOF; err != nil && !e.last {
		return err
	}
	e.encoded = base64.StdEncoding.AppendEncode(e.encoded[:0], e.raw[:count])
	e.pending = e.encoded
	return nil
}

func (e *imageEncoder) close() error {
	if e.file == nil {
		return nil
	}
	file := e.file
	e.file = nil
	return file.Close()
}

// unreadableImages 在送出時發現圖片無法讀取後，找出需要改以文字註明的圖片。
// 圖片可能整批遺失，因此一併檢查其餘圖片，不逐張重送。
func (m *Model) unreadableImages(ctx context.Context, err error, request domain.ModelRequest, found map[string]bool) bool {
	var unreadable *unreadableImageError
	if ctx.Err() != nil || !errors.As(err, &unreadable) || found[unreadable.id] {
		return false
	}
	found[unreadable.id] = true
	for _, message := range request.History {
		for _, image := range message.Images {
			if file, err := request.OpenImage(ctx, image); err != nil {
				found[image.ID] = true
			} else {
				_ = file.Close()
			}
		}
	}
	m.logger.Warn("stored images are unreadable; sending a note instead", "images", len(found), "error", err)
	return true
}

const maxImageID = 128

// omitImages 回傳可以送出的歷史：模型不接受、曾被拒收或已無法讀取的圖片，改以文字註明。
func (m *Model) omitImages(request domain.ModelRequest, model string, unreadable map[string]bool) []domain.Message {
	if !slices.ContainsFunc(request.History, func(message domain.Message) bool { return len(message.Images) > 0 }) {
		return request.History
	}
	noImages := request.OpenImage == nil || m.rejectsImages(model)
	noPDFs := request.OpenImage == nil || m.rejectsPDFs(model)
	history := slices.Clone(request.History)
	for index := range history {
		message := &history[index]
		if len(message.Images) == 0 {
			continue
		}
		has := func(pdf bool, matches func(domain.ImageRef) bool) bool {
			return slices.ContainsFunc(message.Images, func(image domain.ImageRef) bool { return image.PDF() == pdf && matches(image) })
		}
		rejected := func(image domain.ImageRef) bool { _, found := m.rejectedImages.Load(image.ID); return found }
		missing := func(image domain.ImageRef) bool { return unreadable[image.ID] }
		switch {
		case noImages, has(false, rejected):
			*message = domain.OmitImages(*message, domain.ImagesNotAccepted)
		case has(false, missing):
			*message = domain.OmitImages(*message, domain.ImagesUnreadable)
		}
		switch {
		case noPDFs, has(true, rejected):
			*message = domain.OmitPDFs(*message, domain.PDFsNotAccepted)
		case has(true, missing):
			*message = domain.OmitPDFs(*message, domain.PDFsUnreadable)
		}
	}
	return history
}

// textOnlyLifetime 之後再試一次圖片：本機伺服器可能已用相同名稱載入支援圖片的模型。再被拒收也只多一次
// 不計費的請求，歷史仍與先前送出的相同。
const textOnlyLifetime = time.Hour

func (m *Model) rejectsImages(model string) bool { return rejectedRecently(&m.textOnlyModels, model) }

// rejectsPDFs 與圖片分開記錄：接受圖片的服務不一定接受 PDF。
func (m *Model) rejectsPDFs(model string) bool { return rejectedRecently(&m.noPDFModels, model) }

func rejectedRecently(models *sync.Map, model string) bool {
	since, found := models.Load(model)
	return found && time.Since(since.(time.Time)) < textOnlyLifetime
}

var (
	// 各服務沒有共同的錯誤碼，例如「model does not support images」「unknown variant `image_url`」
	// 「image input is not supported」；較簡單的相容服務只說 content 必須是字串。
	imageErrorPattern = regexp.MustCompile(`(?i)image|vision|multi-?modal|mmproj|(valid|be an?|expected|expected an?) string`)
	// 例如「unknown content part type: file」「A maximum of 100 PDF pages may be provided」。
	pdfErrorPattern      = regexp.MustCompile(`(?i)\b(pdfs?|files?|documents?|pages?|input_file|file_data)\b`)
	textOnlyErrorPattern = regexp.MustCompile(`(?i)support|unknown variant|vision|multi-?modal|mmproj|string`)
)

// rejectImages 在上游因圖片或 PDF 拒收請求時記住；應移除後重送時回傳要顯示的說明，否則回傳空字串。
// 模型不支援時之後都不送；只有個別檔案有問題時，只略過這次送出的檔案。
func (m *Model) rejectImages(err error, model string, history []domain.Message) string {
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) {
		return ""
	}
	var images, pdfs []string
	for _, message := range history {
		for _, image := range message.Images {
			if image.PDF() {
				pdfs = append(pdfs, image.ID)
			} else {
				images = append(images, image.ID)
			}
		}
	}
	message := strings.ReplaceAll(providerErr.Code+" "+providerErr.Message, model, "")
	aboutPDF, aboutImage := len(pdfs) > 0, len(images) > 0
	switch providerErr.StatusCode {
	case 413: // 整個請求過大，圖片與 PDF 是最大的部分。
	case 0, 400, 404, 415, 422, 500, 501:
		mentionsImage := imageErrorPattern.MatchString(message)
		// 同時送出兩種內容而錯誤只提到圖片時，保留 PDF；沒有圖片時，問題只可能出在 PDF。
		aboutPDF = aboutPDF && (pdfErrorPattern.MatchString(message) || mentionsImage && !aboutImage)
		aboutImage = aboutImage && mentionsImage
	default:
		return ""
	}
	// 一次只移除一種：先移除 PDF，仍被拒收時才移除圖片。
	ids, models, progress := images, &m.textOnlyModels, imagesRejectedProgress
	if aboutPDF {
		ids, models, progress = pdfs, &m.noPDFModels, pdfsRejectedProgress
	} else if !aboutImage {
		return ""
	}
	if providerErr.StatusCode != 413 && textOnlyErrorPattern.MatchString(message) {
		models.Store(model, time.Now())
	} else {
		for _, id := range ids {
			m.rejectedImages.Store(id, true)
		}
	}
	m.logger.Warn("provider rejected attached content; resending without it", "model", model, "pdf", aboutPDF, "count", len(ids), "status", providerErr.StatusCode)
	return progress
}

const (
	imagesRejectedProgress = "上游不接受圖片，改以文字說明重送。"
	pdfsRejectedProgress   = "上游不接受 PDF，改以文字說明重送。"
)
