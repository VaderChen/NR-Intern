package files

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadToolReturnsImages(t *testing.T) {
	root := t.TempDir()
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewGray(image.Rect(0, 0, 9, 9))); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(root, "large.png")
	for name, data := range map[string][]byte{"picture.txt": picture.Bytes(), "large.png": picture.Bytes(), "program.png": {0x7F, 'E', 'L', 'F', 0, 0, 0}} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(large, maxImageBytes+1); err != nil {
		t.Fatal(err)
	}
	read := func(name string) (string, bool, [][]byte) {
		result, err := NewReadTool(0).Execute(t.Context(), fileInvocation(root, "file_read", map[string]any{"path": name}), nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.Content, result.IsError, result.Images
	}
	// 依內容判斷，不看副檔名。
	if content, failed, images := read("picture.txt"); failed || len(images) != 1 || !bytes.Equal(images[0], picture.Bytes()) || !strings.Contains(content, "picture.txt") {
		t.Errorf("%s（%v，%d 張）", content, failed, len(images))
	}
	if content, failed, images := read("large.png"); !failed || images != nil || !strings.Contains(content, "請先縮小或裁切") {
		t.Errorf("過大的圖片：%s", content)
	}
	if _, failed, images := read("program.png"); !failed || images != nil {
		t.Error("其他二進位檔案不應當成圖片")
	}
}
