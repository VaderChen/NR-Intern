package application

import "time"

// idleMemoryDelay 避免連續提問或計畫迴圈的下一輪緊接著開始時白做一次。
const idleMemoryDelay = 5 * time.Second

// scheduleIdleMemoryLocked 在最後一個 Run 結束後安排歸還記憶體。
//
// 閒置時不會配置記憶體，Go 執行環境因此要等兩分鐘的強制回收才開始歸還，同時執行多個對話之後會長時間占用
// 用不到的記憶體。主動歸還一次約需 1 毫秒；只在工作結束後做，閒置期間沒有定期喚醒。
func (s *Service) scheduleIdleMemoryLocked() {
	if len(s.active) > 0 || s.closed {
		return
	}
	if s.idleMemory == nil {
		s.idleMemory = time.AfterFunc(idleMemoryDelay, s.releaseIdleMemory)
		return
	}
	s.idleMemory.Reset(idleMemoryDelay)
}

func (s *Service) releaseIdleMemory() {
	s.mu.Lock()
	idle := len(s.active) == 0 && !s.closed
	s.mu.Unlock()
	if idle {
		s.freeMemory()
	}
}
