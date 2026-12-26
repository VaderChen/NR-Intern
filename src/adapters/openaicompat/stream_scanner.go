package openaicompat

import (
	"bufio"
	"bytes"
	"io"
)

const (
	// 多數串流片段只有數百位元組；緩衝區從小開始，遇到較長的行才倍增。
	streamBufferSize = 8 * 1024
	maxStreamLine    = 16 * 1024 * 1024
)

func newStreamScanner(reader io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, streamBufferSize), maxStreamLine)
	return scanner
}

// streamData 累積同一個 SSE 事件的 data 欄位，並在事件之間重複使用同一塊記憶體。
// 內容只在下一次 add 之前有效；JSON 解碼會複製字串與 RawMessage，不會留下參照。
type streamData []byte

// add 收下一行 data 欄位；不是 data 欄位時回傳 false。多行以換行相接。
func (d *streamData) add(line []byte) bool {
	value, found := bytes.CutPrefix(line, []byte("data:"))
	if !found {
		return false
	}
	if len(*d) > 0 {
		*d = append(*d, '\n')
	}
	*d = append(*d, bytes.TrimSpace(value)...)
	return true
}
