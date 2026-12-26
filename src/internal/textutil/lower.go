package textutil

import (
	"encoding/binary"
	"slices"
	"unicode"
	"unicode/utf8"
)

const (
	lowBits  = 0x0101010101010101
	highBits = 0x8080808080808080
)

// AppendLower 與 strings.ToLower 的結果相同，但寫進呼叫端重複使用的緩衝區。不分大小寫的搜尋主要花在這裡，
// 因此 ASCII 一次處理 8 個，沒有大小寫之分的中日韓文字直接複製。
func AppendLower(destination, value []byte) []byte {
	destination = slices.Grow(destination, len(value))
	for len(value) > 0 {
		if len(value) >= 8 {
			if word := binary.LittleEndian.Uint64(value); word&highBits == 0 {
				// 每個 byte 都小於 0x80，相加不會進位；相加後最高位元為 1 分別代表 >= 'A' 與 > 'Z'。
				upper := (word + (0x80-'A')*lowBits) &^ (word + (0x80-'Z'-1)*lowBits) & highBits
				destination = binary.LittleEndian.AppendUint64(destination, word|upper>>2)
				value = value[8:]
				continue
			}
		}
		character := value[0]
		switch {
		case character < utf8.RuneSelf:
			if 'A' <= character && character <= 'Z' {
				character += 'a' - 'A'
			}
			destination = append(destination, character)
			value = value[1:]
		case 0xE3 <= character && character <= 0xE9 && len(value) >= 3 && value[1]&0xC0 == 0x80 && value[2]&0xC0 == 0x80: // U+3000 到 U+9FFF。
			destination = append(destination, value[0], value[1], value[2])
			value = value[3:]
		default:
			decoded, width := utf8.DecodeRune(value)
			destination = utf8.AppendRune(destination, unicode.ToLower(decoded))
			value = value[width:]
		}
	}
	return destination
}
