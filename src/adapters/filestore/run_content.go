package filestore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"AgenticService/src/domain"
)

// runPlace 是一個 Run 最近一次儲存在檔案中的位置。
type runPlace struct {
	offset  int64
	length  int
	journal bool // 位於異動檔；範圍是一整行 runJournalEntry。
	cold    bool // 提問與結果只留在檔案，見 coolLocked。
}

// errRunContentChanged 代表檔案內容已不是這個程式寫入的那一份。
var errRunContentChanged = errors.New("stored run content changed")

// coolLocked 讓已結束的 Run 不再把提問與結果留在記憶體。
//
// 這些全文占紀錄的大部分，而畫面從對話紀錄顯示內容；結束後只有單筆查詢、列出與匯出會讀取，
// 屆時再從檔案取回。狀態、用量與時間等欄位仍在記憶體，因此佔用不隨回覆長度增加。
func (r *RunRepository) coolLocked(id string) {
	run, place := r.runs[id], r.places[id]
	if place.length == 0 || place.cold || r.protected[id] || !terminalRunStatus(run.Status) {
		return
	}
	delete(r.reasoning, id)
	if run.Result != nil && run.Result.Message.Reasoning != "" {
		// 檔案不保存思考內容；目前程序結束前仍要能讀到。
		r.reasoning[id] = run.Result.Message.Reasoning
	}
	run.Input, run.Result, place.cold = "", nil, true
	r.runs[id], r.places[id] = run, place
}

// loadLocked 回傳完整的 Run，必要時從檔案取回全文。
func (r *RunRepository) loadLocked(id string, files *runFiles) (domain.Run, error) {
	run, place := cloneRun(r.runs[id]), r.places[id]
	if !place.cold {
		return run, nil
	}
	raw, err := files.read(place)
	if err != nil {
		return domain.Run{}, fmt.Errorf("read run %q: %w", id, err)
	}
	var stored struct {
		ID     string            `json:"id"`
		Input  string            `json:"input"`
		Result *domain.RunResult `json:"result"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil || stored.ID != id {
		return domain.Run{}, fmt.Errorf("read run %q: %w", id, errRunContentChanged)
	}
	run.Input, run.Result = stored.Input, stored.Result
	if run.Result != nil {
		run.Result.Message.Reasoning = r.reasoning[id]
	}
	return run, nil
}

// storedLocked 回傳重寫整份檔案時可以原樣搬移的內容；nil 代表改用記憶體中的 Run。
//
// 執行期間檔案被外部改動時，全文無法取回，仍要保住狀態與用量，不能讓後續的 Run 都無法儲存。
func (r *RunRepository) storedLocked(id string, files *runFiles) ([]byte, error) {
	place := r.places[id]
	if !place.cold {
		return nil, nil
	}
	raw, err := files.read(place)
	if errors.Is(err, errRunContentChanged) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read run %q: %w", id, err)
	}
	var stored struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &stored) != nil || stored.ID != id {
		return nil, nil
	}
	if bytes.IndexByte(raw, '\n') < 0 {
		return raw, nil
	}
	// 舊版本以縮排格式寫出，改為每筆一行。
	var line bytes.Buffer
	err = json.Compact(&line, raw)
	return line.Bytes(), err
}

// runFiles 在一次操作中讀取數筆內容，每個檔案只開啟一次。
type runFiles struct {
	store, journal string
	opened         [2]*os.File
}

func (r *RunRepository) files() *runFiles {
	return &runFiles{store: r.filePath, journal: r.journalPath()}
}

func (f *runFiles) read(place runPlace) ([]byte, error) {
	index, path := 0, f.store
	if place.journal {
		index, path = 1, f.journal
	}
	if f.opened[index] == nil {
		file, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, errRunContentChanged
		}
		if err != nil {
			return nil, err
		}
		f.opened[index] = file
	}
	data := make([]byte, place.length)
	if _, err := f.opened[index].ReadAt(data, place.offset); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errRunContentChanged
		}
		return nil, err
	}
	if !place.journal {
		// 位置從欄位名稱之後算起，舊格式在冒號前後可能有空白。
		return bytes.TrimLeft(data, ": \t\r\n"), nil
	}
	var entry struct {
		Run json.RawMessage `json:"run"`
	}
	if json.Unmarshal(data, &entry) != nil {
		return nil, errRunContentChanged
	}
	return entry.Run, nil
}

func (f *runFiles) close() {
	for index, file := range f.opened {
		if file != nil {
			_ = file.Close()
			f.opened[index] = nil
		}
	}
}
