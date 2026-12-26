package filestore

import (
	"bufio"
	"io"
)

const maxLineBuffer = 64 * 1024

// 每一步都會讀幾次 transcript 與事件檔的尾段；固定保留兩份緩衝區，不必每次重新配置與清零。
// 不用 sync.Pool：堆積很小時垃圾回收頻繁，每次都會把它清空。
var lineReaders = make(chan *bufio.Reader, 2)

func borrowLineReader(source io.Reader) *bufio.Reader {
	select {
	case reader := <-lineReaders:
		reader.Reset(source)
		return reader
	default:
		return bufio.NewReaderSize(source, maxLineBuffer)
	}
}

// returnLineReader 之後，先前 ReadSlice 回傳的內容不可再使用。
func returnLineReader(reader *bufio.Reader) {
	reader.Reset(nil)
	select {
	case lineReaders <- reader:
	default:
	}
}
