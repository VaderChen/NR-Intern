package ports

import (
	"context"
	"io"
	"sync"
)

// RunResources 保存工具在一次 Run 之內建立、必須隨 Run 結束釋放的資源，例如背景程序。
type RunResources struct {
	runID  string
	mu     sync.Mutex
	closed bool
	values map[any]io.Closer
}

type runResourcesKey struct{}

// WithRunResources 建立這次 Run 的資源範圍；呼叫端必須在 Run 結束時 Close。
func WithRunResources(ctx context.Context, runID string) (context.Context, *RunResources) {
	resources := &RunResources{runID: runID, values: map[any]io.Closer{}}
	return context.WithValue(ctx, runResourcesKey{}, resources), resources
}

// RunResourcesFrom 回傳目前 Run 的資源範圍；不在 Run 之內時為 nil。
func RunResourcesFrom(ctx context.Context) *RunResources {
	resources, _ := ctx.Value(runResourcesKey{}).(*RunResources)
	return resources
}

// RunID 回傳所屬的 Run；不在 Run 之內時為空字串。
func (r *RunResources) RunID() string {
	if r == nil {
		return ""
	}
	return r.runID
}

// Load 回傳 key 對應的資源，沒有時建立。Run 已結束或不在 Run 之內時回傳 nil。
func (r *RunResources) Load(key any, create func() io.Closer) io.Closer {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	value, exists := r.values[key]
	if !exists && create != nil {
		value = create()
		r.values[key] = value
	}
	return value
}

// Close 釋放全部資源，之後不能再建立。
func (r *RunResources) Close() error {
	r.mu.Lock()
	values := r.values
	r.closed, r.values = true, nil
	r.mu.Unlock()
	var first error
	for _, value := range values {
		if err := value.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}
