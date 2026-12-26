//go:build windows

package filestore

import "os"

// stillLinked 在 Windows 無法由檔案資訊得知，一律由呼叫端改查路徑。
func stillLinked(os.FileInfo) bool { return false }
