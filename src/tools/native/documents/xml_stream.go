package documents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
)

// partStream 邊解壓邊解析一個 XML 部件。encoding/xml 對每個標記都要配置記憶體，因此不需要的
// 元素改以位元組比對整段跳過。decoder 直接使用 bufio.Reader，不會多讀，兩者可以交替使用。
type partStream struct {
	*xml.Decoder
	ctx   context.Context
	part  *limitedPart
	input *bufio.Reader
}

const streamBufferBytes = 64 * 1024

func newPartStream(ctx context.Context, part *limitedPart) *partStream {
	input := bufio.NewReaderSize(part, streamBufferBytes)
	return &partStream{Decoder: xml.NewDecoder(input), ctx: ctx, part: part, input: input}
}

// discard 略過已緩衝的內容；這些位元組不會進入 decoder，因此不計入解析量。
func (s *partStream) discard(count int) {
	discarded, _ := s.input.Discard(count)
	s.part.skipped += int64(discarded)
}

// skipElements 從目前位置連續跳過名稱為 name 的完整元素，直到 keep 回傳 true（nil 代表全部跳過）、遇到其他內容，
// 或開頭標記的寫法不尋常為止；停下的位置交回 decoder 解析。只能在 decoder 剛回傳 StartElement
// 或 EndElement 之後呼叫，此時 decoder 沒有保留尚未處理的位元組。
func (s *partStream) skipElements(name string, keep func(attributes []byte) bool) error {
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		if !s.skipSpace() {
			return nil
		}
		tag, prefix, ok := s.peekStartTag(name)
		if !ok {
			return nil
		}
		body := tag[1+len(prefix)+len(name) : len(tag)-1]
		if keep != nil && keep(body) {
			return nil
		}
		namespace, empty := string(prefix), bytes.HasSuffix(body, []byte("/"))
		s.discard(len(tag))
		if empty {
			continue
		}
		if err := s.skipPastEnd(namespace, name); err != nil {
			return err
		}
	}
}

func (s *partStream) skipSpace() bool {
	for {
		next, err := s.input.Peek(1)
		if err != nil {
			return false
		}
		if next[0] != ' ' && next[0] != '\n' && next[0] != '\r' && next[0] != '\t' {
			return true
		}
		s.discard(1)
	}
}

// peekStartTag 只預覽完整的開頭標記，不消耗。標記長到放不進緩衝區時交給 decoder。
func (s *partStream) peekStartTag(name string) (tag, prefix []byte, ok bool) {
	for size := 256; ; size = min(size*4, streamBufferBytes) {
		window, err := s.input.Peek(size)
		if len(window) < 2 || window[0] != '<' {
			return nil, nil, false
		}
		quote := byte(0)
		for index := 1; index < len(window); index++ {
			switch character := window[index]; {
			case quote != 0:
				if character == quote {
					quote = 0
				}
			case character == '"' || character == '\'':
				quote = character
			case character == '>':
				tag = window[:index+1]
				end := bytes.IndexAny(tag, " \t\r\n/>")
				if colon := bytes.IndexByte(tag[1:end], ':'); colon >= 0 {
					prefix = tag[1 : colon+2]
				}
				return tag, prefix, string(tag[1+len(prefix):end]) == name
			}
		}
		if err != nil || size == streamBufferBytes {
			return nil, nil, false
		}
	}
}

// skipPastEnd 跳到 name 元素的結尾之後；已在該元素內部，內部可以再有同名的元素。
// 註解、CDATA 與處理指令可能包含相同文字，要整段略過。
func (s *partStream) skipPastEnd(prefix, name string) error {
	opening, closing := []byte("<"+prefix+name), []byte("</"+prefix+name)
	for depth := 1; depth > 0; {
		// 至少看到標記的下一個字元，才能分辨名稱開頭相同的其他元素。
		window, err := s.window(len(closing) + 1)
		if err != nil {
			return err
		}
		position, found := 0, byte(0)
		for found == 0 {
			next := bytes.IndexByte(window[position:], '<')
			if next < 0 {
				position = len(window)
				break
			}
			position += next
			rest := window[position:]
			if len(rest) <= len(closing) {
				break
			}
			switch {
			case rest[1] == '!' || rest[1] == '?':
				found = '!'
			case bytes.HasPrefix(rest, closing) && endsTagName(rest[len(closing)]):
				found = '/'
			case bytes.HasPrefix(rest, opening) && endsTagName(rest[len(opening)]):
				found = '<'
			default:
				position++
			}
		}
		s.discard(position)
		switch found {
		case '!':
			err = s.skipMarkup()
		case '/':
			depth--
			err = s.skipPast([]byte(">"))
		case '<':
			tag, _, ok := s.peekStartTag(name)
			if !ok {
				return fmt.Errorf("unsupported markup in <%s%s>", prefix, name)
			}
			if !bytes.HasSuffix(tag, []byte("/>")) {
				depth++
			}
			s.discard(len(tag))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func endsTagName(character byte) bool {
	return bytes.IndexByte([]byte("> \t\r\n/"), character) >= 0
}

func (s *partStream) skipMarkup() error {
	for _, markup := range []struct{ open, close string }{{"<!--", "-->"}, {"<![CDATA[", "]]>"}, {"<?", "?>"}} {
		if head, _ := s.input.Peek(len(markup.open)); string(head) == markup.open {
			s.discard(len(markup.open))
			return s.skipPast([]byte(markup.close))
		}
	}
	return s.skipPast([]byte(">"))
}

func (s *partStream) skipPast(end []byte) error {
	for {
		window, err := s.window(len(end))
		if err != nil {
			return err
		}
		if found := bytes.Index(window, end); found >= 0 {
			s.discard(found + len(end))
			return nil
		}
		s.discard(len(window) - len(end) + 1)
	}
}

// window 回傳目前已緩衝的內容，至少 minimum 個位元組；元素沒有結束就讀完視為檔案損壞。
func (s *partStream) window(minimum int) ([]byte, error) {
	window, err := s.input.Peek(max(minimum, s.input.Buffered()))
	if len(window) >= minimum {
		return window, nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return nil, err
}

// tagAttribute 從開頭標記取出屬性值；只用於數字屬性，不處理跳脫字元。
func tagAttribute(attributes []byte, name string) string {
	for len(attributes) > 0 {
		attributes = bytes.TrimLeft(attributes, " \t\r\n/")
		equals := bytes.IndexByte(attributes, '=')
		if equals < 0 {
			return ""
		}
		key := bytes.TrimRight(attributes[:equals], " \t\r\n")
		attributes = bytes.TrimLeft(attributes[equals+1:], " \t\r\n")
		if len(attributes) == 0 || attributes[0] != '"' && attributes[0] != '\'' {
			return ""
		}
		end := bytes.IndexByte(attributes[1:], attributes[0])
		if end < 0 {
			return ""
		}
		if string(key) == name {
			return string(attributes[1 : end+1])
		}
		attributes = attributes[end+2:]
	}
	return ""
}
