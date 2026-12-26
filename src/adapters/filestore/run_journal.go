package filestore

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"AgenticService/src/domain"
)

const (
	runJournalVersion = 1
	// runJournalLimit 是異動檔的大小上限，到達後併回 runs.json。重寫整份的成本分攤到上百個 Run，
	// 啟動時多讀的內容也不超過這個大小。
	runJournalLimit = 512 << 10
)

// 異動檔記錄 runs.json 之後的變更，一行一筆。一個 Run 會儲存三次以上，每次都重寫所有 Run 的話，
// 成本隨歷史增加，而真正改變的只有一筆。
//
// 第一行記下所依據的 runs.json 的識別碼，不相符就整份忽略：併回後來不及刪除的異動檔不會讓已刪除的
// 對話復原，由舊版本改寫過 runs.json 時也以改寫後的內容為準。識別碼每次重寫都不同，不能改用內容雜湊，
// 因為刪除對話後的內容可能與先前完全相同。正常關閉時會先併回，退回舊版本不會遺失紀錄。
//
// 與 runs.json 相同，寫入後不強制同步到磁碟；完整內容以對話紀錄與事件檔為準。
type runJournalHeader struct {
	Version  int    `json:"version"`
	Revision string `json:"revision"`
}

type runJournalEntry struct {
	Run    *domain.Run `json:"run,omitempty"`
	Pruned []string    `json:"pruned,omitempty"`
}

func (r *RunRepository) journalPath() string {
	return filepath.Join(filepath.Dir(r.filePath), "runs-journal.jsonl")
}

// commitLocked 保存一筆變更與同時淘汰的項目。記憶體隔離對話只留在記憶體，見 persistedRun。
func (r *RunRepository) commitLocked(run domain.Run, removed []domain.Run) error {
	entry := runJournalEntry{}
	if value, ok := persistedRun(run); ok {
		entry.Run = &value
	}
	for _, value := range removed {
		if !volatileRun(value) {
			entry.Pruned = append(entry.Pruned, value.ID)
		}
	}
	if entry.Run == nil && entry.Pruned == nil {
		return nil
	}
	if r.revision == "" || r.journaled < 0 || r.journaled >= runJournalLimit {
		return r.persistLocked()
	}
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	if r.journaled == 0 {
		if err := encoder.Encode(runJournalHeader{Version: runJournalVersion, Revision: r.revision}); err != nil {
			return err
		}
	}
	place := runPlace{offset: r.journaled + int64(data.Len()), journal: true}
	if err := encoder.Encode(entry); err != nil {
		return fmt.Errorf("encode run journal: %w", err)
	}
	place.length = int(r.journaled + int64(data.Len()) - place.offset)
	appended, err := r.appendJournalLocked(data.Bytes())
	if appended && entry.Run != nil {
		r.places[run.ID] = place
	}
	return err
}

// appendJournalLocked 附加到異動檔；無法接續時改為重寫整份，此時回傳 false。
func (r *RunRepository) appendJournalLocked(data []byte) (bool, error) {
	path, flags := r.journalPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND
	if r.journaled == 0 {
		flags |= os.O_TRUNC // 殘留的內容屬於先前的 runs.json。
	}
	file, err := os.OpenFile(path, flags, 0o640)
	if err != nil {
		return false, r.persistLocked()
	}
	if info, err := file.Stat(); err != nil || info.Size() != r.journaled {
		// 檔案被移除或改動，不能接續寫入。
		_ = file.Close()
		return false, r.persistLocked()
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		// 只寫入一部分的內容不可留下，否則下一筆會接在後面。無法移除時，下次改為重寫整份。
		if os.Truncate(path, r.journaled) != nil {
			r.journaled = -1
		}
		return false, fmt.Errorf("append run journal: %w", err)
	}
	r.journaled += int64(len(data))
	return true, nil
}

// removeJournalLocked 移除已併回的異動檔；無法刪除時至少清空內容。
func (r *RunRepository) removeJournalLocked() error {
	path := r.journalPath()
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) || os.Truncate(path, 0) == nil {
		return nil
	}
	return fmt.Errorf("remove run journal: %w", err)
}

// Compact 把異動併回 runs.json，在正常關閉時呼叫。
func (r *RunRepository) Compact() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.journaled == 0 {
		return nil
	}
	return r.persistLocked()
}

// replayJournal 套用異動檔。沒有換行結尾的最後一行是未寫完的儲存，該 Run 維持前一個狀態。
func (r *RunRepository) replayJournal() error {
	file, err := os.Open(r.journalPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read run journal: %w", err)
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 32<<10)
	line, err := reader.ReadBytes('\n')
	var header runJournalHeader
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read run journal: %w", err)
	}
	if err != nil || json.Unmarshal(line, &header) != nil || header.Version != runJournalVersion || header.Revision != r.revision {
		return nil
	}
	size := int64(len(line))
	for number := 2; ; number++ {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if r.journaled = size; len(line) > 0 {
				r.journaled = -1
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read run journal: %w", err)
		}
		var entry runJournalEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("decode run journal line %d: %w", number, err)
		}
		if entry.Run != nil {
			r.rememberUsage(*entry.Run)
			r.addStored(entry.Run.ID, *entry.Run, runPlace{offset: size, length: len(line), journal: true})
		}
		for _, id := range entry.Pruned {
			delete(r.runs, id)
			delete(r.places, id)
		}
		size += int64(len(line))
	}
}
