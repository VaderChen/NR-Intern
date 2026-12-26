package filestore

import (
	"AgenticService/src/domain"
	"bytes"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"

	"github.com/phpdave11/gofpdf"
)

func testImage(t *testing.T, shade uint8) []byte {
	t.Helper()
	pixels := image.NewGray(image.Rect(0, 0, 40, 30))
	for index := range pixels.Pix {
		pixels.Pix[index] = shade + uint8(index)
	}
	var output bytes.Buffer
	if err := png.Encode(&output, pixels); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func newImageStore(t *testing.T) (*ImageRepository, string, string) {
	t.Helper()
	root, session := t.TempDir(), "session_1"
	store, err := NewImageRepository(root)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "sessions", session)
	if err := os.MkdirAll(directory, 0o750); err != nil {
		t.Fatal(err)
	}
	return store, session, directory
}

func readImage(t *testing.T, store *ImageRepository, session string, image domain.ImageRef, wrap func(io.Reader) io.Reader) ([]byte, error) {
	t.Helper()
	file, err := store.Open(t.Context(), session, image)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(wrap(file))
}

func TestImageRepositoryStoresEachImageOnce(t *testing.T) {
	store, session, directory := newImageStore(t)
	data := testImage(t, 1)
	first, err := store.Save(t.Context(), session, data)
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.Save(t.Context(), session, data)
	other, otherErr := store.Save(t.Context(), session, testImage(t, 9))
	if err != nil || otherErr != nil || again != first || other.ID == first.ID {
		t.Fatalf("%v %v %+v %+v %+v", err, otherErr, first, again, other)
	}
	if first.Width != 40 || first.Height != 30 || first.Size != int64(len(data)) || first.MediaType != "image/png" {
		t.Errorf("%+v", first)
	}
	files, err := os.ReadDir(filepath.Join(directory, "images"))
	if err != nil || len(files) != 2 {
		t.Errorf("共有 %d 個檔案（%v）", len(files), err)
	}
	for _, wrap := range []func(io.Reader) io.Reader{func(reader io.Reader) io.Reader { return reader }, iotest.OneByteReader} {
		if read, err := readImage(t, store, session, first, wrap); err != nil || !bytes.Equal(read, data) {
			t.Errorf("讀回 %d bytes：%v", len(read), err)
		}
	}
}

// 送出與先前不同的圖片會讓對話內容前後不一，因此內容不符時一律視為無法讀取。
func TestImageRepositoryRefusesModifiedImages(t *testing.T) {
	store, session, directory := newImageStore(t)
	saved, err := store.Save(t.Context(), session, testImage(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "images", saved.ID+".png")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(original)
	changed[len(changed)/2] ^= 1
	for name, content := range map[string][]byte{"內容不同": changed, "較長": append(bytes.Clone(original), 0), "較短": original[:9]} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		read, err := readImage(t, store, session, saved, func(reader io.Reader) io.Reader { return reader })
		if !errors.Is(err, domain.ErrNotFound) || len(read) == len(original) {
			t.Errorf("%s：讀到 %d bytes，%v", name, len(read), err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(t.Context(), session, saved); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("檔案不存在時：%v", err)
	}
}

func TestImageRepositoryRejectsUnsafeReferences(t *testing.T) {
	store, session, directory := newImageStore(t)
	saved, err := store.Save(t.Context(), session, testImage(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, reference := range []domain.ImageRef{
		{ID: "image_../../x", MediaType: "image/png"}, {ID: "../" + saved.ID, MediaType: "image/png"}, {ID: saved.ID, MediaType: "text/html"}, {},
	} {
		if _, err := store.Open(t.Context(), session, reference); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("%+v：%v", reference, err)
		}
	}
	if _, err := store.Open(t.Context(), "../"+session, saved); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("Session 含路徑時：%v", err)
	}
	if _, err := store.Save(t.Context(), session, []byte("不是圖片")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("內容不是圖片時：%v", err)
	}
	// 對話刪除後才完成的圖片不能重新建立對話目錄。
	if err := os.RemoveAll(directory); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(t.Context(), session, testImage(t, 1)); err == nil {
		t.Error("對話已刪除時應回傳錯誤")
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("留下了對話目錄：%v", err)
	}
}

// PDF 的位元組不能改動：供應商依原檔解析，重新編碼可能遺失字型或欄位。
func TestImageRepositoryStoresPDFsUnchanged(t *testing.T) {
	store, session, directory := newImageStore(t)
	document := gofpdf.New("P", "mm", "A4", "")
	document.AddPage()
	document.AddPage()
	var output bytes.Buffer
	if err := document.Output(&output); err != nil {
		t.Fatal(err)
	}
	data := output.Bytes()
	reference, err := store.Save(t.Context(), session, data)
	if err != nil || !reference.PDF() || reference.Pages != 2 || reference.Size != int64(len(data)) || reference.Width != 0 {
		t.Fatalf("%+v %v", reference, err)
	}
	if files, _ := filepath.Glob(filepath.Join(directory, "images", "*.pdf")); len(files) != 1 {
		t.Errorf("檔案：%v", files)
	}
	if read, err := readImage(t, store, session, reference, iotest.OneByteReader); err != nil || !bytes.Equal(read, data) {
		t.Errorf("讀回 %d bytes：%v", len(read), err)
	}
	if _, err := store.Save(t.Context(), session, data[:len(data)/2]); err == nil {
		t.Error("不完整的 PDF 不應保存")
	}
}
