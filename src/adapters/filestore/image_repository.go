package filestore

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/imagefit"
	"AgenticService/src/internal/pdfinfo"
	"AgenticService/src/ports"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	imageDirectory = "images"
	imageIDPrefix  = "image_"
)

var _ ports.ImageStore = (*ImageRepository)(nil)

// ImageRepository 把送給模型的圖片與 PDF 存在 Session 目錄下、Agent 工作目錄之外。工具改不到這份內容，
// 歷史中的圖片因此不會變動；刪除對話時一併移除。
type ImageRepository struct {
	sessionsRoot string
	roots        atomic.Pointer[ProjectRoots]
	// fitting 讓圖片逐張處理：解碼一張大圖需要數十 MB，多張同時進行會讓記憶體用量倍增。
	fitting sync.Mutex
}

func NewImageRepository(dataDir string) (*ImageRepository, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, fmt.Errorf("%w: data directory is required", domain.ErrInvalidInput)
	}
	return &ImageRepository{sessionsRoot: filepath.Join(dataDir, "sessions")}, nil
}

// SetProjectRoots 讓圖片跟著所屬 Session 走；隔離專案的圖片只能留在 RAM disk。
func (r *ImageRepository) SetProjectRoots(roots ProjectRoots) {
	if roots == nil {
		r.roots.Store(nil)
		return
	}
	r.roots.Store(&roots)
}

func (r *ImageRepository) Save(ctx context.Context, sessionID string, data []byte) (domain.ImageRef, error) {
	r.fitting.Lock()
	defer r.fitting.Unlock()
	if err := ctx.Err(); err != nil {
		return domain.ImageRef{}, err
	}
	var image domain.ImageRef
	if pdfinfo.Is(data) {
		pages, err := pdfinfo.Pages(data)
		if err != nil {
			return domain.ImageRef{}, fmt.Errorf("%w: %w", domain.ErrInvalidInput, err)
		}
		image = domain.ImageRef{MediaType: domain.PDFMediaType, Pages: pages}
	} else {
		fitted, err := imagefit.Fit(data)
		if err != nil {
			return domain.ImageRef{}, fmt.Errorf("%w: %v", domain.ErrInvalidInput, err)
		}
		data = fitted.Data
		image = domain.ImageRef{MediaType: fitted.MediaType, Width: fitted.Width, Height: fitted.Height}
	}
	sum := sha256.Sum256(data)
	image.ID, image.Size = imageIDPrefix+hex.EncodeToString(sum[:]), int64(len(data))
	path, err := r.path(sessionID, image)
	if err != nil {
		return domain.ImageRef{}, err
	}
	if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() && info.Size() == image.Size {
		return image, nil
	}
	// 不建立上層目錄：對話可能剛被刪除，不能因此留下只有圖片的目錄。
	if err := os.Mkdir(filepath.Dir(path), 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return domain.ImageRef{}, fmt.Errorf("create image directory: %w", err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".image-*")
	if err != nil {
		return domain.ImageRef{}, fmt.Errorf("save image: %w", err)
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.Write(data)
	if err = errors.Join(err, temporary.Close()); err == nil {
		err = replaceFile(temporary.Name(), path)
	}
	if err != nil {
		return domain.ImageRef{}, fmt.Errorf("save image: %w", err)
	}
	return image, nil
}

// Open 邊讀邊核對內容與 ID 是否相符；不送出與先前不同的圖片。
func (r *ImageRepository) Open(ctx context.Context, sessionID string, image domain.ImageRef) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := r.path(sessionID, image)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() != image.Size {
		return nil, fmt.Errorf("%w: image %q", domain.ErrNotFound, image.ID)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open image: %w", err)
	}
	return &imageReader{file: file, left: image.Size, sum: sha256.New(), id: image.ID}, nil
}

// imageReader 在交出最後一段內容之前核對雜湊值。
type imageReader struct {
	file *os.File
	left int64
	sum  hash.Hash
	id   string
}

func (r *imageReader) Read(target []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	count, err := r.file.Read(target[:min(int64(len(target)), r.left)])
	r.sum.Write(target[:count])
	if r.left -= int64(count); r.left == 0 && imageIDPrefix+hex.EncodeToString(r.sum.Sum(nil)) != r.id || err == io.EOF && r.left > 0 {
		return 0, fmt.Errorf("%w: image %q was modified", domain.ErrNotFound, r.id)
	}
	return count, err
}

func (r *imageReader) Close() error { return r.file.Close() }

func (r *ImageRepository) path(sessionID string, image domain.ImageRef) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	extension := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", domain.PDFMediaType: ".pdf"}[image.MediaType]
	if !safeStoreID(sessionID, "session_") || !safeStoreID(image.ID, imageIDPrefix) || extension == "" {
		return "", fmt.Errorf("%w: invalid session or image reference", domain.ErrInvalidInput)
	}
	root, _, err := resolveVolatileRoot(&r.roots, sessionID, r.sessionsRoot)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, sessionID, imageDirectory, image.ID+extension), nil
}
