package domain

import "cmp"

// PDFMediaType 是原檔送給模型的 PDF 所用的格式名稱。
const PDFMediaType = "application/pdf"

// ImageRef 指向一張隨訊息送給模型的圖片，或一份直接送給模型的 PDF。內容保存在對話私有目錄，以雜湊命名、
// 寫入後不再變動；歷史中的同一份內容每次都相同，上游的提示快取才不會失效。
type ImageRef struct {
	ID        string `json:"id"`
	MediaType string `json:"media_type"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Size      int64  `json:"size"`
	// Pages 與 Name 只用在 PDF。
	Pages int    `json:"pages,omitempty"`
	Name  string `json:"name,omitempty"`
	// Source 是從較大的 PDF 取出頁面時的來源（原檔雜湊與頁碼）。重新組合的檔案每次位元組都不同，
	// 不能以 ID 判斷是否相同。
	Source string `json:"source,omitempty"`
}

func (r ImageRef) PDF() bool { return r.MediaType == PDFMediaType }

// ContentKey 相同代表內容相同。
func (r ImageRef) ContentKey() string { return cmp.Or(r.Source, r.ID) }

const (
	ImagesNotAccepted = "圖片沒有送出：目前的模型或設定不接受圖片"
	ImagesTooOld      = "較早的圖片已省略"
	ImagesTooLarge    = "圖片沒有附上：超過目前模型的 Context 可容納的大小"
	ImagesUnreadable  = "圖片內容已不存在，沒有送出"

	PDFsNotAccepted = "PDF 沒有直接送出：目前的模型或設定不接受 PDF"
	PDFsTooOld      = "較早的 PDF 已省略"
	PDFsTooLarge    = "PDF 沒有直接附上：超過目前模型的 Context 可容納的大小"
	PDFsUnreadable  = "PDF 內容已不存在，沒有送出"
)

// OmitImages 移除訊息的圖片並在文字註明，模型才不會以為自己看得到；PDF 不受影響。
// 相同的訊息與原因一定產生相同的文字；Harness 與轉接層都用它，歷史才會逐位元組一致。
func OmitImages(message Message, reason string) Message {
	return omitContent(message, reason, func(image ImageRef) bool { return !image.PDF() })
}

// OmitPDFs 移除訊息的 PDF 並在文字註明；圖片不受影響。
func OmitPDFs(message Message, reason string) Message {
	return omitContent(message, reason, ImageRef.PDF)
}

// OmitRepeatedPDFs 移除前面的訊息已經附上的 PDF，並把這則訊息的 PDF 記入 seen。同一份檔案重複附上只會重複計費。
func OmitRepeatedPDFs(message Message, seen map[string]bool) Message {
	var kept []ImageRef
	for _, image := range message.Images {
		if image.PDF() {
			if seen[image.ContentKey()] {
				continue
			}
			seen[image.ContentKey()] = true
		}
		kept = append(kept, image)
	}
	if len(kept) == len(message.Images) {
		return message
	}
	message.Images = kept
	message.Content += "\n\n[相同的 PDF 已附在前面的訊息，不再重複附上。]"
	return message
}

func omitContent(message Message, reason string, matches func(ImageRef) bool) Message {
	var kept []ImageRef
	for _, image := range message.Images {
		if !matches(image) {
			kept = append(kept, image)
		}
	}
	if len(kept) == len(message.Images) {
		return message
	}
	message.Images = kept
	message.Content += "\n\n[" + reason + "；需要內容時請用工具處理原始檔案。]"
	return message
}
