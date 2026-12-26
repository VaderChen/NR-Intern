package toolutil

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf8"
)

// LimitedBuffer 保存有上限的程序輸出。超過上限時保留開頭與結尾：編譯與測試的錯誤原因
// 多半在最後，只留開頭會剛好把它丟掉。
type LimitedBuffer struct {
	mu   sync.Mutex
	head bytes.Buffer
	// tail 是環狀緩衝區，開頭寫滿之後才配置；next 是下一個寫入位置。
	tail  []byte
	next  int
	limit int
	total int64
}

func NewLimitedBuffer(limit int) *LimitedBuffer {
	if limit <= 0 {
		limit = 128 * 1024
	}
	return &LimitedBuffer{limit: limit}
}

func (b *LimitedBuffer) headLimit() int { return b.limit - b.limit/2 }

func (b *LimitedBuffer) Write(value []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(value)
	b.total += int64(written)
	if room := b.headLimit() - b.head.Len(); room > 0 {
		count := min(room, len(value))
		_, _ = b.head.Write(value[:count])
		value = value[count:]
	}
	capacity := b.limit / 2
	if len(value) > capacity {
		value = value[len(value)-capacity:]
		b.tail, b.next = b.tail[:0], 0
	}
	// 還沒寫滿時逐步加長，小量輸出不必先配置整塊。
	if room := capacity - len(b.tail); room > 0 && len(value) > 0 {
		count := min(room, len(value))
		b.tail = append(b.tail, value[:count]...)
		value = value[count:]
	}
	for len(value) > 0 {
		count := copy(b.tail[b.next:], value)
		b.next = (b.next + count) % len(b.tail)
		value = value[count:]
	}
	return written, nil
}

var copyBuffers = sync.Pool{New: func() any { return new([32 * 1024]byte) }}

// ReadFrom 讓 os/exec 複製輸出時共用緩衝；否則每個命令的標準輸出與錯誤輸出各配置一塊。
func (b *LimitedBuffer) ReadFrom(source io.Reader) (int64, error) {
	buffer := copyBuffers.Get().(*[32 * 1024]byte)
	defer copyBuffers.Put(buffer)
	total := int64(0)
	for {
		count, err := source.Read(buffer[:])
		if count > 0 {
			_, _ = b.Write(buffer[:count])
			total += int64(count)
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

func (b *LimitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	omitted := b.total - int64(b.head.Len()+len(b.tail))
	var output strings.Builder
	if omitted == 0 {
		output.Grow(int(b.total))
		output.Write(b.head.Bytes())
		output.Write(b.tail)
		return output.String()
	}
	// 截斷點可能落在一個字的中間，兩側都退到完整的字。
	head := b.head.Bytes()
	for cut := 1; cut < utf8.UTFMax && cut <= len(head); cut++ {
		if start := len(head) - cut; utf8.RuneStart(head[start]) {
			if !utf8.FullRune(head[start:]) {
				omitted += int64(cut)
				head = head[:start]
			}
			break
		}
	}
	older, newer := b.tail[b.next:], b.tail[:b.next]
	for range utf8.UTFMax - 1 {
		first := &older
		if len(older) == 0 {
			first = &newer // 半個字可能跨過環狀緩衝區的接縫。
		}
		if len(*first) == 0 || utf8.RuneStart((*first)[0]) {
			break
		}
		*first = (*first)[1:]
		omitted++
	}
	note := fmt.Sprintf("\n[output truncated：省略中間 %d bytes]\n", omitted)
	output.Grow(len(head) + len(note) + len(older) + len(newer))
	output.Write(head)
	output.WriteString(note)
	output.Write(older)
	output.Write(newer)
	return output.String()
}

func (b *LimitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total > int64(b.head.Len()+len(b.tail))
}

// Total 是程序實際輸出的 bytes，包含沒有保存的部分。
func (b *LimitedBuffer) Total() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}
