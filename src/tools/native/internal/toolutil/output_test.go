package toolutil

import (
	"bytes"
	"io"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"unicode/utf8"
)

// 不論程序分成幾次寫入，結果只取決於全部輸出：沒超過上限時逐字相同，
// 超過時是開頭與結尾，而且保存量不超過上限。
func TestLimitedBufferKeepsBothEnds(t *testing.T) {
	random := rand.New(rand.NewSource(3))
	for round := range 400 {
		limit := 1 + random.Intn(64)
		source := make([]byte, random.Intn(200))
		for index := range source {
			source[index] = byte('a' + index%26)
		}
		buffer := NewLimitedBuffer(limit)
		for rest := source; len(rest) > 0; {
			count := 1 + random.Intn(min(len(rest), 90))
			if written, err := buffer.Write(rest[:count]); written != count || err != nil {
				t.Fatalf("Write = %d %v", written, err)
			}
			rest = rest[count:]
		}
		got := buffer.String()
		if buffer.Total() != int64(len(source)) || buffer.Truncated() != (len(source) > limit) {
			t.Fatalf("第 %d 輪：total=%d truncated=%v，實際 %d／上限 %d", round, buffer.Total(), buffer.Truncated(), len(source), limit)
		}
		if len(source) <= limit {
			if got != string(source) {
				t.Fatalf("未超過上限卻改變內容：%q", got)
			}
			continue
		}
		head, tail := source[:limit-limit/2], source[len(source)-limit/2:]
		if !strings.HasPrefix(got, string(head)+"\n[output truncated") || !strings.HasSuffix(got, "]\n"+string(tail)) {
			t.Fatalf("上限 %d、輸出 %d：%q", limit, len(source), got)
		}
		if stored := buffer.head.Len() + len(buffer.tail); stored != limit {
			t.Fatalf("保存 %d bytes，上限 %d", stored, limit)
		}
	}
}

func TestLimitedBufferCutsAtWholeCharacters(t *testing.T) {
	text := strings.Repeat("編譯失敗🙂", 40)
	for limit := 1; limit < 80; limit++ {
		buffer := NewLimitedBuffer(limit)
		for index := range len(text) {
			_, _ = buffer.Write([]byte{text[index]})
		}
		got := buffer.String()
		if !utf8.ValidString(got) {
			t.Fatalf("上限 %d 留下不完整的字：%q", limit, got)
		}
		head, rest, found := strings.Cut(got, "\n[output truncated：省略中間 ")
		_, tail, closed := strings.Cut(rest, " bytes]\n")
		if !found || !closed || !strings.HasPrefix(text, head) || !strings.HasSuffix(text, tail) {
			t.Fatalf("上限 %d：%q", limit, got)
		}
	}
}

// 無效的 UTF-8 只在截斷點附近整理，不改寫程序原本的輸出。
func TestLimitedBufferKeepsBinaryOutput(t *testing.T) {
	binary := bytes.Repeat([]byte{0xff, 0x80}, 50)
	buffer := NewLimitedBuffer(1000)
	_, _ = buffer.Write(binary)
	if buffer.String() != string(binary) {
		t.Fatal("完整輸出被改寫")
	}
	small := NewLimitedBuffer(20)
	_, _ = small.Write(binary)
	if got := small.String(); !strings.Contains(got, "output truncated") || len(got) < 20 {
		t.Fatalf("%q", got)
	}
}

// os/exec 經由 ReadFrom 複製輸出；共用的緩衝不可讓同時執行的命令互相混入內容。
func TestLimitedBufferReadsConcurrently(t *testing.T) {
	var group sync.WaitGroup
	for index := range 16 {
		group.Go(func() {
			source := bytes.Repeat([]byte{byte('a' + index)}, 100_000+index)
			buffer := NewLimitedBuffer(1 << 20)
			read, err := io.Copy(buffer, iotest.HalfReader(bytes.NewReader(source)))
			if read != int64(len(source)) || err != nil || buffer.String() != string(source) {
				t.Errorf("第 %d 份：讀到 %d（%v），內容相同=%v", index, read, err, buffer.String() == string(source))
			}
		})
	}
	group.Wait()
	broken := NewLimitedBuffer(100)
	read, err := broken.ReadFrom(io.MultiReader(strings.NewReader("前段"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	if read != int64(len("前段")) || err != io.ErrUnexpectedEOF || broken.String() != "前段" {
		t.Fatalf("讀取失敗時應保留已讀到的內容並回傳錯誤：%d %v %q", read, err, broken.String())
	}
}
