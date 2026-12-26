package bootstrap

import (
	"os"
	"runtime"
)

const (
	minProcessors = 4
	maxProcessors = 8
)

// LimitParallelism 讓程式最多使用一半的處理器（介於 4 到 8 個）執行 Go 程式碼。
//
// 這個程式大多在等待模型、磁碟與子程序；Go 執行環境卻會依處理器數量保留記憶體區塊、
// 執行緒與 GC 工作區，核心越多占用越高。取一半時，8 個大量搜尋同時執行的時間與不設限
// 相同；固定為 4 更省記憶體，但會慢一成以上。數據見 docs/ai-agent/DEVELOPMENT.md。
//
// 只影響本程式，不影響 Shell 或文件轉換啟動的子程序；等待系統呼叫的工作也不受此限。
// 使用者以環境變數 GOMAXPROCS 明確指定，或容器配額較低時，不更動原本的值。
func LimitParallelism() {
	if os.Getenv("GOMAXPROCS") != "" {
		return
	}
	current := runtime.GOMAXPROCS(0)
	if limit := processorLimit(current); limit < current {
		runtime.GOMAXPROCS(limit)
	}
}

func processorLimit(available int) int {
	return min(available, max(minProcessors, min(available/2, maxProcessors)))
}
