package ports

import (
	"AgenticService/src/domain"
	"context"
	"io"
)

// ImageStore 保存要送給模型的圖片與 PDF。圖片會先縮小到適合的尺寸，PDF 保留原檔；相同內容只存一份。
type ImageStore interface {
	Save(ctx context.Context, sessionID string, data []byte) (domain.ImageRef, error)
	// Open 讀到的內容與保存時不同時，在讀完之前回傳錯誤。
	Open(ctx context.Context, sessionID string, image domain.ImageRef) (io.ReadCloser, error)
}
