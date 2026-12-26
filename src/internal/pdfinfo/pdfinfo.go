// Package pdfinfo 檢查一份 PDF 能不能原檔送給模型。
package pdfinfo

import (
	"bytes"
	"errors"
	"fmt"

	pdf "github.com/ledongthuc/pdf"
)

var (
	ErrEncrypted = errors.New("PDF is encrypted")
	ErrNoPages   = errors.New("PDF does not contain any pages")
)

// Is 依內容判斷是不是 PDF，不看副檔名。
func Is(data []byte) bool { return bytes.HasPrefix(data, []byte("%PDF-")) }

// Pages 回傳頁數。有密碼保護、結構損毀或沒有頁面的檔案上游都會拒收，因此回傳錯誤。
func Pages(data []byte) (pages int, err error) {
	defer func() {
		// 解析套件遇到損毀的內容會 panic。
		if recovered := recover(); recovered != nil {
			pages, err = 0, fmt.Errorf("parse PDF: %v", recovered)
		}
	}()
	if !Is(data) {
		return 0, errors.New("content is not a PDF")
	}
	reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if errors.Is(err, pdf.ErrInvalidPassword) {
		return 0, ErrEncrypted
	}
	if err != nil {
		return 0, fmt.Errorf("parse PDF: %w", err)
	}
	// 空白密碼可以開啟的檔案仍算有保護。
	if !reader.Trailer().Key("Encrypt").IsNull() {
		return 0, ErrEncrypted
	}
	if pages = reader.NumPage(); pages <= 0 {
		return 0, ErrNoPages
	}
	return pages, nil
}
