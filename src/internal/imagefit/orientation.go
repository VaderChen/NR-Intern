package imagefit

import (
	"bytes"
	"encoding/binary"
	"image"
)

// exifOrientation 讀取 JPEG 的 EXIF 方向（1 到 8，1 為正向），並回報檔案是否帶有 EXIF 或 XMP。
func exifOrientation(data []byte) (int, bool) {
	tagged := false
	for offset := 2; offset+4 <= len(data) && data[offset] == 0xFF; {
		marker, size := data[offset+1], int(binary.BigEndian.Uint16(data[offset+2:]))
		if marker == 0xDA || size < 2 || offset+2+size > len(data) {
			break // 之後是影像資料，或區段長度不合理。
		}
		segment := data[offset+4 : offset+2+size]
		if marker == 0xE1 {
			tagged = true
			if tiff, found := bytes.CutPrefix(segment, []byte("Exif\x00\x00")); found {
				return tiffOrientation(tiff), true
			}
		}
		offset += 2 + size
	}
	return 1, tagged
}

func tiffOrientation(data []byte) int {
	if len(data) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if data[0] == 'I' {
		order = binary.LittleEndian
	}
	offset := int64(order.Uint32(data[4:]))
	if offset+2 > int64(len(data)) {
		return 1
	}
	entries := data[offset+2:]
	for range order.Uint16(data[offset:]) {
		if len(entries) < 12 {
			break
		}
		if order.Uint16(entries) == 0x0112 {
			if value := int(order.Uint16(entries[8:])); value >= 1 && value <= 8 {
				return value
			}
			break
		}
		entries = entries[12:]
	}
	return 1
}

// orient 依 EXIF 方向轉正。
func orient(source *image.RGBA, orientation int) *image.RGBA {
	if orientation <= 1 {
		return source
	}
	width, height := source.Rect.Dx(), source.Rect.Dy()
	size := image.Rect(0, 0, width, height)
	if orientation >= 5 {
		size = image.Rect(0, 0, height, width)
	}
	target := image.NewRGBA(size)
	for y := range height {
		for x := range width {
			var to image.Point
			switch orientation {
			case 2:
				to = image.Pt(width-1-x, y)
			case 3:
				to = image.Pt(width-1-x, height-1-y)
			case 4:
				to = image.Pt(x, height-1-y)
			case 5:
				to = image.Pt(y, x)
			case 6:
				to = image.Pt(height-1-y, x)
			case 7:
				to = image.Pt(height-1-y, width-1-x)
			case 8:
				to = image.Pt(y, width-1-x)
			}
			from := source.Pix[y*source.Stride+x*4:][:4]
			copy(target.Pix[to.Y*target.Stride+to.X*4:], from)
		}
	}
	return target
}
