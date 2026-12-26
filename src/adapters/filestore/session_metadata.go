package filestore

import (
	"AgenticService/src/domain"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
)

// maxCachedSessions 限制保留的筆數。列出對話每次都會走過全部，因此滿了之後不淘汰舊的，
// 只是不再增加；淘汰最久未用的反而會讓每一筆都在下次用到之前被換掉。
const maxCachedSessions = 1024

// sessionMetadata 保存已解碼的 session.json。對話清單、每次請求與每個 Run 都要讀取它，
// 內容卻很少改變；檔案的識別、長度或修改時間不同就重新讀取，因此外部修改仍會生效。
type sessionMetadata struct {
	mu    sync.Mutex
	items map[string]cachedSession
}

type cachedSession struct {
	info    os.FileInfo
	session domain.Session
}

// read 的錯誤可用 errors.Is(err, os.ErrNotExist) 判斷檔案不存在。
func (c *sessionMetadata) read(path string) (domain.Session, error) {
	c.mu.Lock()
	cached, ok := c.items[path]
	c.mu.Unlock()
	if ok {
		if info, err := os.Stat(path); err == nil && sameTranscript(cached.info, info) {
			return cloneSession(cached.session), nil
		}
		c.forget(path)
	}
	file, err := os.Open(path)
	if err != nil {
		return domain.Session{}, fmt.Errorf("read session: %w", err)
	}
	defer file.Close()
	// 先取得識別再讀取內容：讀取期間若有修改，下次比對就會不同。
	info, err := file.Stat()
	if err != nil {
		return domain.Session{}, fmt.Errorf("read session: %w", err)
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(file, data); err != nil {
		return domain.Session{}, fmt.Errorf("read session: %w", err)
	}
	var session domain.Session
	if err := json.Unmarshal(data, &session); err != nil {
		return domain.Session{}, fmt.Errorf("decode session: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) < maxCachedSessions {
		if c.items == nil {
			c.items = map[string]cachedSession{}
		}
		c.items[path] = cachedSession{info: info, session: cloneSession(session)}
	}
	return session, nil
}

func (c *sessionMetadata) forget(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.items, path)
}

// cloneSession 讓呼叫端可以改寫 Metadata 與指標欄位，不影響保留的內容。
func cloneSession(session domain.Session) domain.Session {
	session.Metadata = cloneAnyMap(session.Metadata)
	if session.PinnedAt != nil {
		value := *session.PinnedAt
		session.PinnedAt = &value
	}
	return session
}
