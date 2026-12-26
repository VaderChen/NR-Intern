package harness

import (
	"sync"
	"time"
)

const (
	// sessionMemoryLifetime 之後上游的提示快取多半已失效，沿用舊狀態不再有好處。
	sessionMemoryLifetime = time.Hour
	// sessionMemoryLimit 是記住的對話數上限，超過時移除最久沒用的。
	sessionMemoryLimit = 256
)

// sessionMemory 記住每個對話最近一次請求的狀態，讓下一次請求沿用或比對。
// 執行期間只存在記憶體；部分內容另存於對話目錄（見 conversation_state.go），遺失只影響快取，不影響正確性。
type sessionMemory[T any] struct {
	mu    sync.Mutex
	items map[string]sessionMemoryItem[T]
}

type sessionMemoryItem[T any] struct {
	value  T
	usedAt time.Time
}

func (m *sessionMemory[T]) load(sessionID string, now time.Time) (T, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.items[sessionID]
	if !ok || now.Sub(item.usedAt) > sessionMemoryLifetime {
		delete(m.items, sessionID)
		var none T
		return none, false
	}
	return item.value, true
}

func (m *sessionMemory[T]) store(sessionID string, value T, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]sessionMemoryItem[T]{}
	}
	for id, item := range m.items {
		if now.Sub(item.usedAt) > sessionMemoryLifetime {
			delete(m.items, id)
		}
	}
	m.items[sessionID] = sessionMemoryItem[T]{value: value, usedAt: now}
	if len(m.items) <= sessionMemoryLimit {
		return
	}
	oldest, oldestAt := "", now
	for id, item := range m.items {
		if id != sessionID && !item.usedAt.After(oldestAt) {
			oldest, oldestAt = id, item.usedAt
		}
	}
	delete(m.items, oldest)
}

// drop 移除一個對話的紀錄。
func (m *sessionMemory[T]) drop(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, sessionID)
}

// recent 回傳仍在有效期內的項目。
func (m *sessionMemory[T]) recent(now time.Time) map[string]sessionMemoryItem[T] {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := make(map[string]sessionMemoryItem[T], len(m.items))
	for id, item := range m.items {
		if now.Sub(item.usedAt) <= sessionMemoryLifetime {
			items[id] = item
		}
	}
	return items
}
