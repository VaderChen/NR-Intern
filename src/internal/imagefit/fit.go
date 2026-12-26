// Package imagefit 把圖片整理成適合送給模型的大小與格式。
//
// 圖片會留在對話歷史中，每一步都重新送出。原尺寸的螢幕截圖有數 MB，而且模型會自行縮小，
// 或直接以原尺寸計費；先縮小一次，之後每一步的上傳量與 token 都比較少。
package imagefit

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // 註冊解碼器。
	"image/jpeg"
	"image/png"

	_ "golang.org/x/image/webp" // 註冊解碼器。
)

const (
	// MaxEdge 是長邊上限。一般螢幕截圖縮到這個大小仍看得清楚文字；Claude 同一請求超過 20 張時，
	// 單邊也必須在 3,000 以內。
	MaxEdge = 2_000
	// maxPixels 限制解碼所需的記憶體：檔案很小的圖片也可能宣告極大的尺寸。
	maxPixels = 50_000_000
	// maxSourceEdge 是 JPEG 的尺寸上限，其他格式比照。
	maxSourceEdge = 65_535
	// maxOriginalBytes 以內的 PNG 與 JPEG 直接沿用；base64 後仍低於各服務最嚴格的單張 5 MB。
	maxOriginalBytes = 3_500_000
	// maxPNGBytes 以上改用 JPEG：照片存成 PNG 會大上數倍。
	maxPNGBytes = 1_500_000
	jpegQuality = 85
)

type Image struct {
	Data          []byte
	MediaType     string
	Width, Height int
}

// Fit 回傳可直接送出的 PNG 或 JPEG。尺寸合適的原檔不重新編碼；動畫只取第一格。
func Fit(data []byte) (Image, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("不支援或損壞的圖片格式：%w", err)
	}
	if config.Width <= 0 || config.Height <= 0 || max(config.Width, config.Height) > maxSourceEdge || config.Width > maxPixels/config.Height {
		return Image{}, fmt.Errorf("圖片尺寸 %d×%d 超過上限", config.Width, config.Height)
	}
	// 相機照片以 EXIF 記錄方向與拍攝地點。模型不讀方向，地點也不該送出，因此一律轉正後重新編碼。
	orientation, tagged := 1, false
	if format == "jpeg" {
		orientation, tagged = exifOrientation(data)
	}
	if (format == "png" || format == "jpeg" && !tagged) && max(config.Width, config.Height) <= MaxEdge && len(data) <= maxOriginalBytes {
		return Image{Data: data, MediaType: "image/" + format, Width: config.Width, Height: config.Height}, nil
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("圖片無法解碼：%w", err)
	}
	width, height := fitted(source.Bounds().Dx(), source.Bounds().Dy())
	pixels := orient(shrink(source, width, height), orientation)
	result := Image{MediaType: "image/png", Width: pixels.Rect.Dx(), Height: pixels.Rect.Dy()}
	if format != "jpeg" {
		if result.Data, err = encodePNG(pixels); !errors.Is(err, errPNGTooLarge) {
			return result, err
		}
	}
	if !pixels.Opaque() {
		// JPEG 沒有透明度；直接丟掉會讓透明處變成黑色。
		flat := image.NewRGBA(pixels.Rect)
		draw.Draw(flat, flat.Rect, image.White, image.Point{}, draw.Src)
		draw.Draw(flat, flat.Rect, pixels, image.Point{}, draw.Over)
		pixels = flat
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, pixels, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return Image{}, err
	}
	result.Data, result.MediaType = output.Bytes(), "image/jpeg"
	if len(result.Data) > maxOriginalBytes {
		return Image{}, errors.New("圖片縮小後仍然過大")
	}
	return result, nil
}

var errPNGTooLarge = errors.New("PNG 過大")

// pngOutput 在超過上限時立刻停止編碼，不必等整張完成才改用 JPEG。
type pngOutput struct{ bytes.Buffer }

func (o *pngOutput) Write(data []byte) (int, error) {
	if o.Len()+len(data) > maxPNGBytes {
		return 0, errPNGTooLarge
	}
	return o.Buffer.Write(data)
}

func encodePNG(pixels *image.RGBA) ([]byte, error) {
	var output pngOutput
	err := png.Encode(&output, pixels)
	return output.Bytes(), err
}

func fitted(width, height int) (int, int) {
	edge := max(width, height)
	if edge <= MaxEdge {
		return width, height
	}
	return max(1, (width*MaxEdge+edge/2)/edge), max(1, (height*MaxEdge+edge/2)/edge)
}

// shrink 以面積平均縮小：每個來源像素依覆蓋比例計入，細字不會斷線。逐列處理，除了成品只需要幾列的暫存；
// 通用的縮放函式會為整張圖配置浮點數中間結果，一張螢幕截圖就超過 100 MB。
func shrink(source image.Image, width, height int) *image.RGBA {
	bounds := source.Bounds()
	target := image.NewRGBA(image.Rect(0, 0, width, height))
	if width == bounds.Dx() && height == bounds.Dy() {
		draw.Draw(target, target.Rect, source, bounds.Min, draw.Src)
		return target
	}
	row := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), 1))
	columns := columnShares(bounds.Dx(), width)
	// 右側多留一個像素：最後一欄的來源像素也固定寫入左右兩邊。
	line, sums := make([]uint32, (width+1)*4), make([]uint64, width*4)
	total := uint64(bounds.Dx()) * uint64(bounds.Dy())
	// 以 1/height 列為單位：每個來源列占 height 份，每個成品列占 bounds.Dy() 份。
	written, needed := 0, bounds.Dy()
	for y := range bounds.Dy() {
		draw.Draw(row, row.Rect, source, image.Pt(bounds.Min.X, bounds.Min.Y+y), draw.Src)
		shrinkRow(line, row.Pix, columns)
		for left := height; left > 0; {
			part := min(left, needed)
			for index, value := range line[:len(sums)] {
				sums[index] += uint64(value) * uint64(part)
			}
			left -= part
			if needed -= part; needed > 0 {
				continue
			}
			pixels := target.Pix[written*target.Stride:][:len(sums)]
			for index, value := range sums {
				pixels[index] = byte((value + total/2) / total)
			}
			clear(sums)
			written, needed = written+1, bounds.Dy()
		}
	}
	return target
}

// columnShare 是一個來源像素分給成品像素 index/4 與其右側一個的份數；縮小時最多跨兩個。
type columnShare struct{ index, left, right uint32 }

// columnShares 以 1/width 像素為單位：每個來源像素占 width 份，每個成品像素占 sourceWidth 份。
func columnShares(sourceWidth, width int) []columnShare {
	shares := make([]columnShare, sourceWidth)
	index, needed := 0, sourceWidth
	for x := range shares {
		left := min(width, needed)
		shares[x] = columnShare{index: uint32(index * 4), left: uint32(left), right: uint32(width - left)}
		if needed -= width; needed <= 0 {
			index, needed = index+1, needed+sourceWidth
		}
	}
	return shares
}

// shrinkRow 把一列縮成較少的像素，寫入各色版的加權總和。寬度上限 maxSourceEdge 讓總和不超過 uint32。
func shrinkRow(target []uint32, pixels []byte, columns []columnShare) {
	clear(target)
	for x, share := range columns {
		pixel := pixels[x*4:][:4]
		pair := target[share.index:][:8]
		red, green, blue, alpha := uint32(pixel[0]), uint32(pixel[1]), uint32(pixel[2]), uint32(pixel[3])
		pair[0] += red * share.left
		pair[1] += green * share.left
		pair[2] += blue * share.left
		pair[3] += alpha * share.left
		pair[4] += red * share.right
		pair[5] += green * share.right
		pair[6] += blue * share.right
		pair[7] += alpha * share.right
	}
}
