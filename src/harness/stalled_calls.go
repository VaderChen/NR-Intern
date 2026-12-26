package harness

import (
	"AgenticService/src/domain"
	"fmt"
	"strings"
	"time"
)

const (
	// stalledCallNotice 次相同的失敗之後提醒模型換做法，stalledCallLimit 次之後停止工具並收尾。
	stalledCallNotice = 4
	stalledCallLimit  = 10
	// stalledCallWait 以上才失敗的呼叫視為真的在等待外部狀態，不算原地打轉。
	stalledCallWait = time.Second
)

// stalledCalls 計算同一個呼叫（工具與參數都相同）得到同一個錯誤的次數，任何工具成功就重新計算。
//
// toolLoopGuard 只處理有目標資源的副作用工具；唯讀工具、目錄檢索以及目前不存在的工具一樣會被
// 反覆呼叫，結果不可能改變，卻會一路用完整個回合上限。
type stalledCalls struct {
	counts  map[string]int
	stopped string
}

func (s *stalledCalls) observe(call domain.ToolCall, result domain.ToolExecution, duration time.Duration) string {
	if !result.IsError {
		s.counts = nil
		return ""
	}
	if duration >= stalledCallWait {
		return ""
	}
	if s.counts == nil {
		s.counts = map[string]int{}
	}
	key := toolCallSignature(call) + ":" + toolResultFingerprint(result.Content)
	s.counts[key]++
	name := strings.TrimSpace(call.Name)
	switch count := s.counts[key]; {
	case count >= stalledCallLimit:
		s.stopped = fmt.Sprintf("模型以相同參數呼叫 %s 已失敗 %d 次，結果都相同（%s）。", name, count, firstLine(result.Content))
	case count == stalledCallNotice:
		return fmt.Sprintf("以相同參數呼叫 %s 已連續得到相同錯誤 %d 次，再試一次結果也不會改變。請改用其他工具或參數；沒有其他方法時，依現有結果說明已完成與無法完成的部分。", name, count)
	}
	return ""
}

func (s *stalledCalls) reason() string { return s.stopped }
