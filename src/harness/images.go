package harness

import (
	"AgenticService/src/domain"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// maxImageFileBytes 是單一附件圖片的讀取上限。
	maxImageFileBytes = 20 << 20
	// maxRequestPDFBytes 與 maxRequestPDFPages 是一次請求最多帶的 PDF 總量與頁數，也是單一檔案的上限。
	// 多數模型一次請求最多接受 100 頁。
	maxRequestPDFBytes = 12 << 20
	maxRequestPDFPages = 100
	// maxResultImages 是一次工具結果最多附上的圖片數。
	maxResultImages = 8
	// 一次請求最多帶的圖片數與總量。圖片每一步都會重新送出，截圖類工作很快就會累積到服務的請求大小上限。
	maxRequestImages     = 20
	maxRequestImageBytes = 24 << 20
	// imageDropStep 讓超過上限時一次省略一批。每多一張就省略一張的話，每一步都會改變歷史中段，
	// 後面的提示快取全部失效。
	imageDropStep = 10
)

type imageInputKey struct{}

// withImageInput 記下這個 Run 啟動時的設定。
func withImageInput(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, imageInputKey{}, enabled)
}

func imageInput(ctx context.Context) bool {
	enabled, _ := ctx.Value(imageInputKey{}).(bool)
	return enabled
}

type pdfInputKey struct{}

// withPDFInput 記下這個 Run 啟動時的設定。
func withPDFInput(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, pdfInputKey{}, enabled)
}

func pdfInput(ctx context.Context) bool {
	enabled, _ := ctx.Value(pdfInputKey{}).(bool)
	return enabled
}

// SetPDFInput 讓管理介面切換是否把 PDF 原檔送給模型；已開始的 Run 維持啟動時的設定。
func (r *Runner) SetPDFInput(enabled bool) {
	if r == nil {
		return
	}
	r.budgetMu.Lock()
	r.PDFInput = enabled
	r.budgetMu.Unlock()
}

func (r *Runner) pdfInputSnapshot() bool {
	r.budgetMu.RLock()
	defer r.budgetMu.RUnlock()
	return r.PDFInput && r.Images != nil
}

// SetImageInput 讓管理介面切換是否把圖片送給模型；已開始的 Run 維持啟動時的設定。
func (r *Runner) SetImageInput(enabled bool) {
	if r == nil {
		return
	}
	r.budgetMu.Lock()
	r.ImageInput = enabled
	r.budgetMu.Unlock()
}

func (r *Runner) imageInputSnapshot() bool {
	r.budgetMu.RLock()
	defer r.budgetMu.RUnlock()
	return r.ImageInput && r.Images != nil
}

// imageOpener 讓轉接層在送出時才讀取圖片；不送圖片時回傳 nil。
func (r *Runner) imageOpener(ctx context.Context, sessionID string) func(context.Context, domain.ImageRef) (io.ReadCloser, error) {
	if !imageInput(ctx) && !pdfInput(ctx) {
		return nil
	}
	return func(ctx context.Context, image domain.ImageRef) (io.ReadCloser, error) {
		return r.Images.Open(ctx, sessionID, image)
	}
}

// attachedImages 保存使用者附件中的圖片與 PDF。無法處理的檔案只留在附件清單，仍可用工具讀取，不影響工作開始。
func (r *Runner) attachedImages(ctx context.Context, input Input, logger *slog.Logger) []domain.ImageRef {
	if !imageInput(ctx) && !pdfInput(ctx) || input.Metadata["attachments"] == nil {
		return nil
	}
	attachments, ok := input.Metadata["attachments"].([]domain.Attachment)
	if !ok {
		encoded, err := json.Marshal(input.Metadata["attachments"])
		if err != nil || json.Unmarshal(encoded, &attachments) != nil {
			return nil
		}
	}
	var images []domain.ImageRef
	for _, attachment := range attachments {
		data := readAttachedFile(attachment.Path, imageInput(ctx), pdfInput(ctx))
		if data == nil {
			continue
		}
		image, err := r.Images.Save(ctx, input.Session.ID, data)
		if err == nil && image.PDF() {
			image.Name = pdfName(attachment.Name)
			err = fitsPDFLimits(images, image)
		}
		if err != nil {
			logger.Warn("attached file was not sent to the model", "attachment_id", attachment.ID, "error", err)
			continue
		}
		images = append(images, image)
	}
	return images
}

// fitsPDFLimits 判斷同一則訊息再加上一份 PDF 是否仍在一次請求的上限之內。
func fitsPDFLimits(images []domain.ImageRef, added domain.ImageRef) error {
	pages, size := pdfTotals(append(slices.Clip(images), added))
	if pages > maxRequestPDFPages || size > maxRequestPDFBytes {
		return fmt.Errorf("PDF 合計 %d 頁、%d bytes，超過一次 %d 頁、%d bytes 的上限", pages, size, maxRequestPDFPages, maxRequestPDFBytes)
	}
	return nil
}

func pdfTotals(images []domain.ImageRef) (pages int, size int64) {
	for _, image := range images {
		if image.PDF() {
			pages += image.Pages
			size += image.Size
		}
	}
	return pages, size
}

// pdfName 是送給模型的檔名，用來對照附件清單。
func pdfName(name string) string {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(strings.ToValidUTF8(name, ""), "\\", "/")))
	if letters := []rune(strings.TrimSuffix(name, filepath.Ext(name))); len(letters) > 100 {
		name = string(letters[:100])
	}
	if name == "" || name == "." || name == "/" {
		name = "document"
	}
	if !strings.EqualFold(filepath.Ext(name), ".pdf") {
		name += ".pdf"
	}
	return name
}

// readAttachedFile 讀取允許送出的圖片或 PDF 附件；其他格式、過大或無法讀取時回傳 nil。附件位於工具可以寫入的目錄，
// 檔案可能在上傳後被換成連結，因此不跟隨指向目錄外的連結。
func readAttachedFile(path string, images, pdfs bool) []byte {
	file, err := os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxImageFileBytes {
		return nil
	}
	header := make([]byte, 512)
	count, _ := io.ReadFull(file, header)
	switch kind := http.DetectContentType(header[:count]); {
	case images && strings.HasPrefix(kind, "image/"):
	case pdfs && kind == domain.PDFMediaType && info.Size() <= maxRequestPDFBytes:
	default:
		return nil
	}
	data := make([]byte, info.Size())
	if _, err := file.ReadAt(data, 0); err != nil && err != io.EOF {
		return nil
	}
	return data
}

// keepResultImages 保存工具回傳的圖片與 PDF，並在結果文字說明是否已附上。
func (r *Runner) keepResultImages(ctx context.Context, sessionID string, result *domain.ToolExecution) []domain.ImageRef {
	received, document := result.Images, result.Document
	result.Images, result.Document = nil, nil
	if document != nil && pdfInput(ctx) {
		image, err := r.keepResultPDF(ctx, sessionID, result.DocumentName, document)
		if err != nil {
			result.Content += fmt.Sprintf("\n[這些頁面無法附上：%v]", err)
			return nil
		}
		result.Content += fmt.Sprintf("\n[已附上 %s，共 %d 頁，可以直接查看畫面]", image.Name, image.Pages)
		return []domain.ImageRef{image}
	}
	if len(received) == 0 {
		return nil
	}
	if !imageInput(ctx) {
		result.Content += "\n[目前的設定不把圖片送給模型；需要內容時請用工具處理原始檔案。]"
		return nil
	}
	var images []domain.ImageRef
	for index, data := range received {
		if index == maxResultImages {
			result.Content += fmt.Sprintf("\n[另有 %d 張圖片沒有附上：一次最多 %d 張。]", len(received)-index, maxResultImages)
			break
		}
		image, err := r.Images.Save(ctx, sessionID, data)
		if err != nil {
			result.Content += fmt.Sprintf("\n[第 %d 張圖片無法附上：%v]", index+1, err)
			continue
		}
		images = append(images, image)
		result.Content += fmt.Sprintf("\n[已附上圖片，%d×%d]", image.Width, image.Height)
	}
	return images
}

func (r *Runner) keepResultPDF(ctx context.Context, sessionID, name string, read func(int64) ([]byte, string, error)) (domain.ImageRef, error) {
	data, source, err := read(maxRequestPDFBytes)
	if err != nil {
		return domain.ImageRef{}, err
	}
	image, err := r.Images.Save(ctx, sessionID, data)
	if err != nil {
		return domain.ImageRef{}, err
	}
	image.Name, image.Source = pdfName(name), source
	return image, fitsPDFLimits(nil, image)
}

// keepPendingImages 讓帶有圖片的目前訊息整則留在歷史最後。UserPrompt 只能放文字；拆開的話圖片要到
// 下一步才會出現，不只晚一步看到，也會改變已送出的內容。
func keepPendingImages(history []domain.Message, userPrompt string, messages []domain.Message, current domain.Message) ([]domain.Message, string) {
	if len(messages) == 0 {
		return history, userPrompt
	}
	last := messages[len(messages)-1]
	if current.ID == "" || last.ID != current.ID || len(last.Images) == 0 {
		return history, userPrompt
	}
	return append(slices.Clip(history), last), ""
}

// visibleImages 回傳這次請求實際會送出圖片的歷史。模型不接受時全部改為文字，超過上限時省略較早的；
// 之後的 token 估算與壓縮判斷才會以真正送出的內容為準。沒有圖片時回傳原本的 slice。
// 單則訊息的圖片超過 maxTokens 時也省略：最新的訊息不能壓縮，小視窗會因為一張截圖而無法繼續。
func (m *ContextManager) visibleImages(ctx context.Context, session domain.Session, messages []sequencedMessage, maxTokens int) []sequencedMessage {
	if !slices.ContainsFunc(messages, func(item sequencedMessage) bool { return len(item.Message.Images) > 0 }) {
		return messages
	}
	accepted, acceptedPDF := imageInput(ctx), pdfInput(ctx)
	if m.Capabilities != nil {
		capabilities := m.Capabilities.Capabilities(session.ProviderID, session.Model)
		accepted, acceptedPDF = accepted && !capabilities.RejectsImages, acceptedPDF && !capabilities.RejectsPDFs
	}
	tooLarge := func(images []domain.ImageRef) bool {
		return m.counter().EstimateMessages([]domain.Message{{Images: images}}) > maxTokens
	}
	result := slices.Clone(messages)
	for index := range result {
		message := &result[index].Message
		if len(message.Images) == 0 {
			continue
		}
		if !accepted {
			*message = domain.OmitImages(*message, domain.ImagesNotAccepted)
		}
		if !acceptedPDF {
			*message = domain.OmitPDFs(*message, domain.PDFsNotAccepted)
		}
		// PDF 仍能用工具讀取文字，因此先省略 PDF，圖片放得下就保留。
		if tooLarge(message.Images) {
			*message = domain.OmitPDFs(*message, domain.PDFsTooLarge)
		}
		if tooLarge(message.Images) {
			*message = domain.OmitImages(*message, domain.ImagesTooLarge)
		}
	}
	pdfBytes := omitOldPDFs(result)
	var holders []int
	count, size := 0, pdfBytes
	for index := range result {
		if images := pictureCount(result[index].Message.Images); images > 0 {
			holders = append(holders, index)
			count += images
			size += imageBytes(result[index].Message.Images)
		}
	}
	for _, index := range holders[:imagesToDrop(result, holders, count, size)] {
		result[index].Message = domain.OmitImages(result[index].Message, domain.ImagesTooOld)
	}
	return result
}

// omitOldPDFs 由新到舊保留 PDF，直到超過一次請求的上限；相同的檔案只附在最早的那一則。回傳保留的總量。
// 上限只在加入新的 PDF 時才會越過，因此不像圖片需要分批省略。
func omitOldPDFs(messages []sequencedMessage) int64 {
	pages, size, full, counted := 0, int64(0), false, map[string]bool{}
	for index := range slices.Backward(messages) {
		if !slices.ContainsFunc(messages[index].Message.Images, domain.ImageRef.PDF) {
			continue
		}
		var added []domain.ImageRef
		for _, image := range messages[index].Message.Images {
			if image.PDF() && !counted[image.ContentKey()] {
				counted[image.ContentKey()] = true
				added = append(added, image)
			}
		}
		addedPages, addedSize := pdfTotals(added)
		if full = full || pages+addedPages > maxRequestPDFPages || size+addedSize > maxRequestPDFBytes; full {
			messages[index].Message = domain.OmitPDFs(messages[index].Message, domain.PDFsTooOld)
			continue
		}
		pages += addedPages
		size += addedSize
	}
	if len(counted) > 0 {
		seen := map[string]bool{}
		for index := range messages {
			messages[index].Message = domain.OmitRepeatedPDFs(messages[index].Message, seen)
		}
	}
	return size
}

// imagesToDrop 回傳要省略圖片的較早訊息數；最新一則帶圖片的訊息一定保留。
// 省略的張數湊滿整批，之後再多幾張也得到相同的結果。
func imagesToDrop(messages []sequencedMessage, holders []int, count int, size int64) int {
	dropped, removed, target := 0, 0, 0
	for ; dropped < len(holders)-1; dropped++ {
		if count <= maxRequestImages && size <= maxRequestImageBytes {
			if target == 0 {
				target = (removed + imageDropStep - 1) / imageDropStep * imageDropStep
			}
			if removed >= target {
				break
			}
		}
		images := messages[holders[dropped]].Message.Images
		count -= pictureCount(images)
		removed += pictureCount(images)
		size -= imageBytes(images)
	}
	return dropped
}

// pictureCount 與 imageBytes 不含 PDF；PDF 另有自己的上限。
func pictureCount(images []domain.ImageRef) int {
	count := 0
	for _, image := range images {
		if !image.PDF() {
			count++
		}
	}
	return count
}

func imageBytes(images []domain.ImageRef) int64 {
	total := int64(0)
	for _, image := range images {
		if !image.PDF() {
			total += image.Size
		}
	}
	return total
}
