package toolutil

import (
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// 有界的程序內路徑鎖，跨 Session 共用；不宣稱能鎖住外部編輯器或 Shell。
var fileWriteLocks [128]sync.Mutex

func fileWriteLock(path string) *sync.Mutex {
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	if resolved, _, err := resolveExistingPath(path); err == nil {
		path = resolved
	}
	// 同一個檔案可能以不同大小寫寫入，折疊後就會使用同一個鎖；不必逐層列出目錄查詢磁碟上的名稱。
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(foldPath(path)))
	return &fileWriteLocks[hash.Sum32()%uint32(len(fileWriteLocks))]
}

// BeforeWrite 在新內容已完整寫入暫存檔、即將取代 path 之前呼叫，供呼叫端保存原本的內容；nil 代表不需要。
// 失敗的寫入不會呼叫；此時仍持有路徑鎖，不可再寫入同一個檔案。
type BeforeWrite func(path string, next []byte)

// AtomicWriteFile 在同一目錄建立暫存檔、sync 後原子替換目標。
func AtomicWriteFile(path string, data []byte, mode os.FileMode, overwrite bool, before BeforeWrite) error {
	lock := fileWriteLock(path)
	lock.Lock()
	defer lock.Unlock()
	return atomicWriteFile(path, data, mode, overwrite, before)
}

// RequireParentDirectory 在寫入前說明缺少的上層目錄與補救方式。
// 直接寫入時系統只會回報暫存檔的路徑，看不出是目錄不存在，也不知道可以一併建立。
func RequireParentDirectory(roots []string, path string) error {
	parent := filepath.Dir(path)
	if _, err := os.Stat(parent); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("上層目錄 %s 不存在，檔案尚未寫入。確認路徑無誤後，以相同參數加上 create_parent=true 重試，會一併建立目錄", DisplayPathInRoots(roots, parent))
	}
	return nil
}

// AtomicUpdateFile 將讀取、前置條件、轉換及寫回放在同一個程序內交易。
func AtomicUpdateFile(path string, limit int, before BeforeWrite, transform func([]byte) ([]byte, error)) ([]byte, []byte, error) {
	lock := fileWriteLock(path)
	lock.Lock()
	defer lock.Unlock()
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("path is not a regular file")
	}
	if limit < 0 || info.Size() > int64(limit) {
		return nil, nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("path is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > limit {
		return nil, nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	if err := file.Close(); err != nil {
		return nil, nil, err
	}
	updated, err := transform(data)
	if err != nil {
		return nil, nil, err
	}
	if len(updated) > limit {
		return nil, nil, fmt.Errorf("edited file would exceed %d bytes", limit)
	}
	if err := atomicWriteFile(path, updated, info.Mode().Perm(), true, before); err != nil {
		return nil, nil, err
	}
	return data, updated, nil
}

func atomicWriteFile(path string, data []byte, mode os.FileMode, overwrite bool, before BeforeWrite) error {
	if mode == 0 {
		mode = 0o640
	}

	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, "."+filepath.Base(path)+"-*")
	if err != nil {
		// 暫存檔就建不出來時，最常見的原因正是空間不足。
		return DescribeWriteError(path, fmt.Errorf("create temporary file: %w", err))
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	cleanup := func() {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
	}
	if err := temporary.Chmod(mode); err != nil {
		cleanup()
		return fmt.Errorf("set temporary file mode: %w", err)
	}
	if err := writeAndSync(temporary, data); err != nil {
		cleanup()
		return DescribeWriteError(path, err)
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("close temporary file: %w", err)
	}
	publish := replacePath
	if !overwrite {
		publish = publishNewPath
	}
	if before != nil {
		// 不覆寫而檔案已存在時，下面必定失敗，沒有內容需要保存。
		if _, statErr := os.Lstat(path); overwrite || errors.Is(statErr, os.ErrNotExist) {
			before(path, data)
		}
	}
	if err := publish(temporaryPath, path); err != nil {
		_ = os.Remove(temporaryPath)
		if !overwrite && errors.Is(err, os.ErrExist) {
			// 系統訊息只有「file exists」與暫存檔路徑，看不出可以怎麼做。
			return fmt.Errorf("%s 已存在，內容沒有改變。要完整取代請以 overwrite=true 重試；只改部分內容請先讀取再編輯：%w", filepath.Base(path), os.ErrExist)
		}
		return fmt.Errorf("replace file: %w", err)
	}
	return nil
}

func writeAndSync(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("write file: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync file: %w", err)
	}
	return nil
}
