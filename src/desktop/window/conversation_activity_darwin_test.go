//go:build darwin && cgo

package window

import "testing"

// 介面會重複回報同一個狀態，也可能在沒有開始時回報結束；兩者都不能重複釋放。
func TestConversationActivityIsBalanced(t *testing.T) {
	for _, active := range []bool{false, true, true, false, false, true, false} {
		setConversationActive(active)
	}
}
