//go:build !windows

package filestore

import (
	"os"
	"syscall"
)

// stillLinked 判斷仍開啟的檔案是否還在目錄中；無法判斷時回傳 false，由呼叫端改查路徑。
func stillLinked(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink > 0
}
