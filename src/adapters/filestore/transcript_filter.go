package filestore

import (
	"AgenticService/src/internal/textutil"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// textFilter 在 JSON 原文裡尋找搜尋文字，用來略過一定不符合的內容；不確定時一律視為可能符合。
type textFilter struct {
	needle []byte
	// caseless 表示沒有任何大寫字母轉成小寫後會變成 needle 裡的字，不必先轉換原文。
	caseless bool
	lowered  []byte
}

// newTextFilter 在搜尋文字為空，或含有會被 JSON 跳脫的字元時回傳 nil，代表不做篩選。
func newTextFilter(text string) *textFilter {
	text = strings.ToLower(text)
	if text == "" {
		return nil
	}
	caseless := true
	for _, value := range text {
		if value == utf8.RuneError || value == '"' || value == '\\' || alwaysEscaped(value) {
			return nil
		}
		// 中日文字與 ASCII 的非字母沒有大小寫；其他字元可能有不只一種大寫，不逐一判斷。
		if (value >= utf8.RuneSelf || unicode.IsLetter(value)) && (value < 0x3000 || value >= 0xa000) {
			caseless = false
		}
	}
	return &textFilter{needle: []byte(text), caseless: caseless}
}

// alwaysEscaped 列出寫入 transcript 時會變成 \u 跳脫的字元；它們不會出現在 needle 裡。
func alwaysEscaped(value rune) bool {
	switch value {
	case '<', '>', '&', 0x7f, '\u2028', '\u2029':
		return true
	}
	return value < ' '
}

func (f *textFilter) mayContain(text []byte) bool {
	if hasUnknownEscape(text) {
		return true
	}
	if !f.caseless {
		f.lowered = textutil.AppendLower(f.lowered[:0], text)
		text = f.lowered
	}
	return bytes.Contains(text, f.needle)
}

// hasUnknownEscape 判斷是否有以 \u 保存、但可能屬於搜尋文字的字元。
func hasUnknownEscape(text []byte) bool {
	for {
		at := bytes.Index(text, []byte(`\u`))
		if at < 0 {
			return false
		}
		if text = text[at+2:]; len(text) < 4 {
			return true
		}
		value, err := strconv.ParseUint(string(text[:4]), 16, 32)
		if err != nil || !alwaysEscaped(rune(value)) {
			return true
		}
	}
}

const (
	scanChunkBytes = 256 << 10
	// maxScanNeedle 以內的搜尋文字才值得先掃描；更長的直接逐則檢查。
	maxScanNeedle = 4 << 10
)

// scanBuffers 讓一次搜尋跨越數百個對話時重複使用同一塊緩衝。
var scanBuffers = sync.Pool{New: func() any { return new(scanBuffer) }}

type scanBuffer struct{ raw, lowered []byte }

// fileMayContain 依序讀過整個檔案，判斷是否可能含有搜尋文字；不解析內容，也不需要索引。
func (f *textFilter) fileMayContain(path string) (bool, error) {
	if len(f.needle) > maxScanNeedle {
		return true, nil
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open session transcript: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, fmt.Errorf("stat session transcript: %w", err)
	}
	remaining := info.Size()
	buffer := scanBuffers.Get().(*scanBuffer)
	scanner := textFilter{needle: f.needle, caseless: f.caseless, lowered: buffer.lowered}
	defer func() {
		buffer.lowered = scanner.lowered
		scanBuffers.Put(buffer)
	}()
	if want := int(min(remaining, scanChunkBytes)); cap(buffer.raw) < want {
		buffer.raw = make([]byte, want)
	}
	// 一段文字的每個字元最多 4 個位元組，轉成小寫後至少 1 個；重疊這麼長，跨越兩段的內容必定完整出現在後一段，
	// 被切斷的字元與跳脫也是。
	overlap := 4*len(f.needle) + 8
	kept := 0
	for remaining > 0 {
		chunk := buffer.raw[:cap(buffer.raw)]
		chunk = chunk[:kept+int(min(remaining, int64(len(chunk)-kept)))]
		if _, err := io.ReadFull(file, chunk[kept:]); err != nil {
			return false, fmt.Errorf("read session transcript: %w", err)
		}
		remaining -= int64(len(chunk) - kept)
		if scanner.mayContain(chunk) {
			return true, nil
		}
		start := max(0, len(chunk)-overlap)
		for back := 1; back < utf8.UTFMax && start > 0 && !utf8.RuneStart(chunk[start]); back++ {
			start--
		}
		kept = copy(buffer.raw[:cap(buffer.raw)], chunk[start:])
	}
	return false, nil
}
