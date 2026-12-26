package openaicompat

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync"
	"time"
)

// 長對話的請求本文有數百 KB，幾乎都是訊息，而且同一個 Run 的下一步只多出最後幾則。
// 整份交給 json.Marshal 會讓編碼緩衝從小慢慢加倍，再複製一次成品，每一步都從頭來過。
// 改為逐則編碼、以分段送出，並讓下一步沿用沒有變動的訊息；
// 輸出與整份編碼逐位元組相同，提示快取不受影響。

// encodeItem 以指標編碼，與整份編碼 slice 時相同，會使用指標接收者的編碼方法。
func encodeItem[T any](item *T) ([]byte, error) { return json.Marshal(item) }

// requestBody 是依序送出的各段內容。各段可能由下一個請求共用，建立後不可修改。
type requestBody struct {
	parts [][]byte
	size  int64
	// images 在送出時才讀取，見 images.go。
	images []bodyImage
	// beta 是這份內容需要的 anthropic-beta 功能。
	beta string
	// fast 表示這份內容要求快速模式。
	fast bool
	// thread 是這份內容使用的訊息執行緒，nil 代表沒有使用。
	thread *claudeThreadUse
	// searches 表示這份內容提供網路搜尋，reply 是接續前已收到的回覆，見 claude_search.go。
	searches bool
	reply    claudeReply
}

func (b *requestBody) add(parts ...[]byte) {
	for _, part := range parts {
		if len(part) > 0 {
			b.parts = append(b.parts, part)
			b.size += int64(len(part))
		}
	}
}

// attach 讓 HTTP Client 以固定長度送出，並能在連線重試或轉址時從頭重讀。
func (b *requestBody) attach(request *http.Request) {
	open := func() (io.ReadCloser, error) { return b.reader(), nil }
	request.Body, _ = open()
	request.GetBody = open
	request.ContentLength = b.size
}

func (b *requestBody) reader() *bodyReader {
	return &bodyReader{parts: b.parts, images: b.images}
}

// bodyReader 每次盡量填滿呼叫端的緩衝；逐段回傳會讓短訊息各自成為一次網路寫入。
type bodyReader struct {
	// mu 讓讀取與關閉互斥：請求取消時，HTTP/2 會在另一個 goroutine 關閉本文。
	mu     sync.Mutex
	closed bool
	parts  [][]byte
	images []bodyImage
	// index 與 offset 是下一個要讀的位置。
	index, offset int
	image         imageEncoder
}

func (r *bodyReader) Read(target []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, http.ErrBodyReadAfterClose
	}
	total := 0
	for total < len(target) {
		if r.offset == 0 && len(r.images) > 0 && r.images[0].before == r.index {
			count, err := r.image.read(r.images[0], target[total:])
			total += count
			if err == io.EOF {
				r.images = r.images[1:]
			} else if err != nil {
				return total, err
			}
			continue
		}
		if r.index == len(r.parts) {
			break
		}
		count := copy(target[total:], r.parts[r.index][r.offset:])
		total += count
		if r.offset += count; r.offset == len(r.parts[r.index]) {
			r.index, r.offset = r.index+1, 0
		}
	}
	if total == 0 && len(target) > 0 {
		return 0, io.EOF
	}
	return total, nil
}

func (r *bodyReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return r.image.close()
}

// itemPlaceholder 是 envelope 裡的空陣列。JSON 字串內的引號一定會跳脫，文字內容不會出現相同的位元組，
// 但工具 schema 可能有同名欄位：呼叫端依自己的欄位順序，以 bytes.Index 或 bytes.LastIndex 找出正確的一個。
func itemPlaceholder(field string) []byte { return []byte(`"` + field + `":[]`) }

var itemSeparator = []byte(",")

// spliceItems 把已編碼的項目放進 at 開始的 placeholder；at 為負值代表找不到。
// 每個項目可以由多段組成。
func spliceItems(envelope []byte, at int, placeholder []byte, count int, item func(index int) [][]byte) (*requestBody, error) {
	if at < 0 {
		return nil, errors.New("request envelope has no item placeholder")
	}
	at += len(placeholder) - 1
	body := &requestBody{parts: make([][]byte, 0, 2*count+4)}
	body.add(envelope[:at])
	for index := range count {
		if index > 0 {
			body.add(itemSeparator)
		}
		body.add(item(index)...)
	}
	body.add(envelope[at:])
	return body, nil
}

const (
	encodedItemsLifetime = time.Minute
	encodedItemsSessions = 8
)

// encodedItems 是一次請求的訊息與各自的編碼，以及訊息以外的部分。
type encodedItems[T any] struct {
	items   []T
	encoded [][]byte
	// envelope 是請求中訊息以外的部分，header 是 Claude 前綴摘要的開頭；兩者幾乎都是工具定義。
	envelope, header encodedValue
	// calls 是工具呼叫的編碼，在組出 items 之前就會用到。
	calls []encodedCalls
}

// encodedValue 是一份內容與它的編碼，建立後不可修改。
type encodedValue struct {
	value any
	data  []byte
}

// encode 在內容相同時沿用先前的編碼。工具 schema 在同一個 Run 內是同一份 map，比較時只需核對指標。
func (previous encodedValue) encode(value any) (encodedValue, error) {
	if previous.data != nil && reflect.DeepEqual(previous.value, value) {
		return previous, nil
	}
	data, err := json.Marshal(value)
	return encodedValue{value: value, data: data}, err
}

// encode 以 marshal 編碼 items，並沿用 previous 中相同位置且內容相同的結果；same 見 same_items.go。
func (previous encodedItems[T]) encode(items []T, marshal func(*T) ([]byte, error), same func(left, right *T) bool) (encodedItems[T], error) {
	current := encodedItems[T]{items: items, encoded: make([][]byte, len(items))}
	match := previous.matcher(same)
	for index := range items {
		if current.encoded[index] = match(index, &items[index]); current.encoded[index] != nil {
			continue
		}
		var err error
		if current.encoded[index], err = marshal(&items[index]); err != nil {
			return encodedItems[T]{}, err
		}
	}
	return current, nil
}

// matcher 回傳查詢函式：同一位置的項目內容相同時回傳先前的編碼，否則為 nil。
func (previous encodedItems[T]) matcher(same func(left, right *T) bool) func(int, *T) []byte {
	return func(index int, item *T) []byte {
		if index >= len(previous.items) || index >= len(previous.encoded) || !same(&previous.items[index], item) {
			return nil
		}
		return previous.encoded[index]
	}
}

// itemCache 在工具執行期間保留上一步的編碼。只有回覆帶工具呼叫、確定還有下一步時才保留；
// 一分鐘內沒有下一步就釋放，因此不會隨對話數量累積。
type itemCache[T any] struct {
	mu       sync.Mutex
	sessions map[string]*cachedItems[T]
}

type cachedItems[T any] struct {
	encodedItems[T]
	expire *time.Timer
}

// take 取出並移除；同一段對話同時有兩個請求時，後到的從頭編碼。
func (c *itemCache[T]) take(sessionID string) encodedItems[T] {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.sessions[sessionID]
	if entry == nil {
		return encodedItems[T]{}
	}
	entry.expire.Stop()
	delete(c.sessions, sessionID)
	return entry.encodedItems
}

func (c *itemCache[T]) keep(sessionID string, value encodedItems[T]) {
	if sessionID == "" || len(value.items) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions == nil {
		c.sessions = map[string]*cachedItems[T]{}
	}
	if previous := c.sessions[sessionID]; previous != nil {
		previous.expire.Stop()
	} else if len(c.sessions) >= encodedItemsSessions {
		return
	}
	entry := &cachedItems[T]{encodedItems: value}
	entry.expire = time.AfterFunc(encodedItemsLifetime, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.sessions[sessionID] == entry {
			delete(c.sessions, sessionID)
		}
	})
	c.sessions[sessionID] = entry
}

func (request chatRequest) encode(previous encodedItems[chatMessage]) (*requestBody, encodedItems[chatMessage], error) {
	messages, err := previous.encode(request.Messages, encodeChatMessage, sameChatMessage)
	if err != nil {
		return nil, messages, err
	}
	// messages 排在工具定義之前，第一個空陣列就是它。
	request.Messages = []chatMessage{}
	if messages.envelope, err = previous.envelope.encode(request); err != nil {
		return nil, messages, err
	}
	envelope := messages.envelope.data
	placeholder := itemPlaceholder("messages")
	body, err := spliceItems(envelope, bytes.Index(envelope, placeholder), placeholder, len(messages.encoded), func(index int) [][]byte {
		return messages.encoded[index : index+1]
	})
	if err == nil {
		body.fast = request.ServiceTier != ""
	}
	return body, messages, err
}
