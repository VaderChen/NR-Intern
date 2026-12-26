package imagefit

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
)

func noise(width, height int) *image.NRGBA {
	random := rand.New(rand.NewPCG(1, uint64(width*height)))
	pixels := image.NewNRGBA(image.Rect(0, 0, width, height))
	for index := range pixels.Pix {
		pixels.Pix[index] = byte(random.Uint32())
		if index%4 == 3 {
			pixels.Pix[index] = 255
		}
	}
	return pixels
}

func pngBytes(t testing.TB, source image.Image) []byte {
	t.Helper()
	var output bytes.Buffer
	if err := png.Encode(&output, source); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func fit(t *testing.T, data []byte) (Image, image.Image) {
	t.Helper()
	result, err := Fit(data)
	if err != nil {
		t.Fatal(err)
	}
	decoded, format, err := image.Decode(bytes.NewReader(result.Data))
	if err != nil {
		t.Fatal(err)
	}
	if bounds := decoded.Bounds(); "image/"+format != result.MediaType || bounds.Dx() != result.Width || bounds.Dy() != result.Height {
		t.Fatalf("內容是 %s %v，回報為 %s %d×%d", format, bounds, result.MediaType, result.Width, result.Height)
	}
	return result, decoded
}

// 尺寸合適的圖片沿用原檔，不重新編碼。
func TestFitKeepsSuitableImages(t *testing.T) {
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, noise(300, 200), nil); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"png": pngBytes(t, noise(300, 200)), "jpeg": photo.Bytes()} {
		if result, _ := fit(t, data); &result.Data[0] != &data[0] {
			t.Errorf("%s 被重新編碼", name)
		}
	}
}

// 縮小的結果必須等於依覆蓋面積計算的平均值，包括不能整除的比例。
func TestShrinkAveragesCoveredArea(t *testing.T) {
	for _, size := range [][4]int{{7, 5, 3, 2}, {10, 10, 5, 5}, {9, 4, 8, 3}, {64, 48, 13, 11}, {5, 1, 1, 1}, {6, 6, 6, 6}, {1, 9, 1, 4}, {300, 3, 299, 3}} {
		source, width, height := noise(size[0], size[1]), size[2], size[3]
		got := shrink(source, width, height)
		total := size[0] * size[1]
		for y := range height {
			for x := range width {
				var sums [3]int
				for sy := range size[1] {
					rows := min((sy+1)*height, (y+1)*size[1]) - max(sy*height, y*size[1])
					for sx := range size[0] {
						columns := min((sx+1)*width, (x+1)*size[0]) - max(sx*width, x*size[0])
						if rows <= 0 || columns <= 0 {
							continue
						}
						for channel := range sums {
							sums[channel] += int(source.Pix[source.PixOffset(sx, sy)+channel]) * rows * columns
						}
					}
				}
				for channel, sum := range sums {
					if want := byte((sum + total/2) / total); got.Pix[got.PixOffset(x, y)+channel] != want {
						t.Fatalf("%v 的 (%d,%d) 色版 %d = %d，應為 %d", size, x, y, channel, got.Pix[got.PixOffset(x, y)+channel], want)
					}
				}
			}
		}
	}
}

func TestFitShrinksLargeImages(t *testing.T) {
	flat := image.NewPaletted(image.Rect(0, 0, 3000, 900), color.Palette{color.White, color.NRGBA{200, 0, 0, 255}, color.Transparent})
	for index := range flat.Pix {
		flat.Pix[index] = uint8(index % 3000 / 1000)
	}
	result, decoded := fit(t, pngBytes(t, flat))
	if result.MediaType != "image/png" || result.Width != 2000 || result.Height != 600 {
		t.Fatalf("%s %d×%d", result.MediaType, result.Width, result.Height)
	}
	if _, _, _, alpha := decoded.At(1900, 10).RGBA(); alpha != 0 {
		t.Error("PNG 應保留透明度")
	}
	// 內容複雜的圖片改用 JPEG；透明處要呈現白色，不是黑色。
	busy := noise(2400, 1200)
	for y := range 1200 {
		for x := range 600 {
			busy.SetNRGBA(x, y, color.NRGBA{})
		}
	}
	result, decoded = fit(t, pngBytes(t, busy))
	if red, _, _, _ := decoded.At(100, 100).RGBA(); result.MediaType != "image/jpeg" || red < 0xF000 {
		t.Errorf("%s，透明處的紅色為 %x", result.MediaType, red)
	}
	var moving bytes.Buffer
	if err := gif.Encode(&moving, flat, nil); err != nil {
		t.Fatal(err)
	}
	if result, _ := fit(t, moving.Bytes()); result.MediaType != "image/png" {
		t.Errorf("GIF 轉成 %s", result.MediaType)
	}
}

// photo 產生左上角為紅色的 JPEG，並加上 APP1 區段。
func photo(t *testing.T, segment []byte) []byte {
	t.Helper()
	pixels := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for y := range 32 {
		for x := range 64 {
			pixels.Set(x, y, color.White)
			if x < 16 && y < 16 {
				pixels.Set(x, y, color.RGBA{255, 0, 0, 255})
			}
		}
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, pixels, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	header := binary.BigEndian.AppendUint16([]byte{0xFF, 0xD8, 0xFF, 0xE1}, uint16(len(segment)+2))
	return append(append(header, segment...), output.Bytes()[2:]...)
}

func exif(order binary.AppendByteOrder, orientation int) []byte {
	mark := "II"
	if order.String() == "BigEndian" {
		mark = "MM"
	}
	data := order.AppendUint16([]byte("Exif\x00\x00"+mark), 42)
	data = order.AppendUint16(order.AppendUint32(data, 8), 1)
	data = order.AppendUint32(order.AppendUint16(order.AppendUint16(data, 0x0112), 3), 1)
	return append(order.AppendUint16(data, uint16(orientation)), 0, 0, 0, 0, 0, 0, 'G', 'P', 'S')
}

// 相機照片要轉正，而且不能把 EXIF 與 XMP（可能有拍攝地點）一起送出。
func TestFitTurnsPhotosUprightAndDropsMetadata(t *testing.T) {
	// 依序是方向 1 到 8 時，紅色區塊在轉正後的位置。
	corners := []string{"左上", "右上", "右下", "左下", "左上", "右上", "右下", "左下"}
	for index, corner := range corners {
		for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
			result, decoded := fit(t, photo(t, exif(order, index+1)))
			if sideways := result.Height > result.Width; sideways != (index >= 4) {
				t.Errorf("方向 %d 的尺寸為 %d×%d", index+1, result.Width, result.Height)
			}
			for name, point := range map[string]image.Point{
				"左上": {4, 4}, "右上": {result.Width - 5, 4}, "左下": {4, result.Height - 5}, "右下": {result.Width - 5, result.Height - 5},
			} {
				_, green, _, _ := decoded.At(point.X, point.Y).RGBA()
				if red := green < 0x4000; red != (name == corner) {
					t.Errorf("方向 %d：%s 是否為紅色 = %v", index+1, name, red)
				}
			}
			if bytes.Contains(result.Data, []byte("GPS")) {
				t.Errorf("方向 %d 仍帶有 EXIF", index+1)
			}
		}
	}
	if result, _ := fit(t, photo(t, []byte("http://ns.adobe.com/xap/1.0/\x00GPS"))); bytes.Contains(result.Data, []byte("GPS")) {
		t.Error("仍帶有 XMP")
	}
}

// 很小的檔案可以宣告極大的尺寸；必須在解碼之前拒絕。
func TestFitRejectsUnusableImages(t *testing.T) {
	huge := pngBytes(t, noise(4, 4))
	for name, size := range map[string][2]uint32{"面積": {30_000, 30_000}, "單邊": {70_000, 1}, "空白": {0, 5}} {
		data := bytes.Clone(huge)
		binary.BigEndian.PutUint32(data[16:], size[0])
		binary.BigEndian.PutUint32(data[20:], size[1])
		binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
		if _, err := Fit(data); err == nil {
			t.Errorf("%s過大的圖片沒有被拒絕", name)
		}
	}
	large := pngBytes(t, noise(2100, 40))
	for name, data := range map[string][]byte{"空檔": nil, "文字": []byte("不是圖片"), "截斷": large[:len(large)/2], "SVG": []byte("<svg xmlns='http://www.w3.org/2000/svg'/>")} {
		if _, err := Fit(data); err == nil {
			t.Errorf("%s沒有被拒絕", name)
		}
	}
}

func FuzzFit(f *testing.F) {
	f.Add(pngBytes(f, noise(3, 2)))
	f.Add(append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0, 30}, exif(binary.LittleEndian, 6)...))
	f.Fuzz(func(t *testing.T, data []byte) {
		exifOrientation(data)
		tiffOrientation(data)
		if config, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil || config.Width*config.Height > 1<<20 {
			return
		}
		if result, err := Fit(data); err == nil && (len(result.Data) == 0 || max(result.Width, result.Height) > MaxEdge) {
			t.Errorf("%d×%d，%d bytes", result.Width, result.Height, len(result.Data))
		}
	})
}
