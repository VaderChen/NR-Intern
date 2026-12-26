package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// pageImages 讓 Harness 把剛才讀取、但沒有文字層的頁面附給模型。只附上選取的頁面：
// 為了一頁掃描圖送出上百頁，每一步都要多付那些頁面的費用。
func pageImages(ctx context.Context, path string, details map[string]any) (string, func(int64) ([]byte, string, error)) {
	first, _ := details["start_page"].(int)
	last, _ := details["end_page"].(int)
	total, _ := details["page_count"].(int)
	name := filepath.Base(path)
	whole := first == 1 && last == total
	if !whole {
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		name = fmt.Sprintf("%s-第%d-%d頁.pdf", stem, first, last)
	}
	return name, func(limit int64) ([]byte, string, error) {
		if whole {
			data, err := readWholeFile(path, limit)
			return data, "", err
		}
		// 原檔再大也可以只取出需要的頁面。
		pages := make([]pdfPageReference, 0, last-first+1)
		for page := first; page <= last; page++ {
			pages = append(pages, pdfPageReference{Path: path, Page: page})
		}
		digest, err := fileDigest(path)
		if err != nil {
			return nil, "", err
		}
		data, err := composePDFPages(ctx, pages)
		if err != nil {
			return nil, "", err
		}
		if int64(len(data)) > limit {
			return nil, "", fmt.Errorf("選取的頁面共 %d bytes，超過 %d bytes 的上限；請縮小頁數範圍", len(data), limit)
		}
		return data, fmt.Sprintf("%s:%d-%d", digest, first, last), nil
	}
}

// fileDigest 讓重讀同一批頁面時認得出內容沒變；重新組合的檔案每次位元組都不同。
func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)[:16]), nil
}

// readWholeFile 讀取整份檔案；過大或不是一般檔案時回傳錯誤，不跟隨指向目錄外的連結。
func readWholeFile(path string, limit int64) ([]byte, error) {
	file, err := os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("檔案有 %d bytes，超過 %d bytes 的上限；請用 start_page／end_page 分段讀取", info.Size(), limit)
	}
	data := make([]byte, info.Size())
	if count, err := file.ReadAt(data, 0); count < len(data) {
		return nil, err
	}
	return data, nil
}
