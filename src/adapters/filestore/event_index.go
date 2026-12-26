package filestore

import (
	"AgenticService/src/domain"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
)

// 索引存已驗證事件的結尾位移，每筆額外 8 bytes；檔案身分、長度或修改時間改變就重建，
// 仍保留原本損壞隔離與尾筆修復。
type eventOffsetIndex struct {
	info os.FileInfo
	ends []int64
	// recent 是最後幾筆已寫入檔案的原始內容（不含換行），建立後不可修改。即時串流幾乎都只讀
	// 剛寫入的那一筆，不必為此重新開檔。只在 Run 執行期間保留，總量不超過 maxRecentEventBytes。
	recent      [][]byte
	recentBytes int
}

const (
	maxRecentEvents     = 32
	maxRecentEventBytes = 64 << 10
)

// remember 記住剛寫入的一筆；終止事件之後不會再有即時讀取，直接釋放。
func (index *eventOffsetIndex) remember(line []byte, eventType string) {
	if len(line) > maxRecentEventBytes || eventType == "run.completed" || eventType == "run.failed" || eventType == "run.canceled" {
		index.recent, index.recentBytes = nil, 0
		return
	}
	index.recent = append(index.recent, line)
	index.recentBytes += len(line)
	drop := 0
	for index.recentBytes > maxRecentEventBytes || len(index.recent)-drop > maxRecentEvents {
		index.recentBytes -= len(index.recent[drop])
		drop++
	}
	if drop > 0 {
		index.recent = slices.Delete(index.recent, 0, drop)
	}
}

// 呼叫端持有該 Run 的 runLock，因此索引不會在讀取期間被 Append 修改。
// held 是仍開啟的事件檔；沒有時改查路徑。
func (r *RunEventRepository) validEventIndex(runID, path string, held *os.File) *eventOffsetIndex {
	r.mu.Lock()
	index, _ := r.indexes.get(runID)
	if held == nil {
		held = r.streams[runID]
	}
	r.mu.Unlock()
	if index == nil || index.info == nil {
		return nil
	}
	if held != nil {
		// 檔案仍開啟時直接查詢，不必每筆事件都重新走訪路徑。刪除或以更名取代會讓連結數歸零，
		// 就地改寫會改變長度或時間，兩者都會使索引失效。
		if info, err := held.Stat(); err == nil && stillLinked(info) {
			if !index.matches(info) {
				return nil
			}
			return index
		}
	}
	info, err := os.Stat(path)
	if err != nil || !index.matches(info) {
		return nil
	}
	return index
}

func (index *eventOffsetIndex) matches(info os.FileInfo) bool {
	return os.SameFile(index.info, info) && info.Size() == index.info.Size() && info.ModTime().Equal(index.info.ModTime())
}

// visitIndexedLines 依序傳入 after 之後最多 limit 筆的原始內容（不含換行）。
// kept 為 true 時內容可以直接保留；否則只在 visit 期間有效。
func visitIndexedLines(ctx context.Context, path string, after int64, limit int, index *eventOffsetIndex, visit func(sequence int64, line []byte, kept bool) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	after = max(after, 0)
	last := int64(len(index.ends) - 1)
	if after >= last {
		return nil
	}
	if remaining := last - after; int64(limit) < remaining {
		last = after + int64(limit)
	}
	if first := int64(len(index.ends)-1) - int64(len(index.recent)); after >= first {
		for sequence := after + 1; sequence <= last; sequence++ {
			if err := visit(sequence, index.recent[sequence-first-1], true); err != nil {
				return err
			}
		}
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.Seek(index.ends[after], io.SeekStart); err != nil {
		return err
	}
	reader := borrowLineReader(io.LimitReader(file, index.ends[last]-index.ends[after]))
	defer returnLineReader(reader)
	var long []byte
	for sequence := after + 1; sequence <= last; {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readTranscriptLine(reader, &long)
		if err != nil {
			return fmt.Errorf("read indexed run event: %w", err)
		}
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		if err := visit(sequence, line, false); err != nil {
			return err
		}
		sequence++
	}
	return nil
}

var errEventIdentity = errors.New("indexed event identity or sequence changed")

func readIndexedEvents(ctx context.Context, path, runID string, after int64, limit int, index *eventOffsetIndex) ([]domain.Event, error) {
	values := []domain.Event{}
	err := visitIndexedLines(ctx, path, after, limit, index, func(sequence int64, line []byte, _ bool) error {
		var event domain.Event
		if err := json.Unmarshal(line, &event); err != nil {
			return err
		}
		if event.RunID != runID || event.Sequence != sequence || event.ID == "" || event.Type == "" {
			return errEventIdentity
		}
		values = append(values, event)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}

// readIndexedRecords 只解析事件的識別欄位，本文原樣回傳。
func readIndexedRecords(ctx context.Context, path, runID string, after int64, limit int, index *eventOffsetIndex) ([]domain.EventRecord, error) {
	values := []domain.EventRecord{}
	err := visitIndexedLines(ctx, path, after, limit, index, func(sequence int64, line []byte, kept bool) error {
		var header struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			RunID    string `json:"run_id"`
			Sequence int64  `json:"sequence"`
		}
		if err := json.Unmarshal(line, &header); err != nil {
			return err
		}
		if header.RunID != runID || header.Sequence != sequence || header.ID == "" || header.Type == "" {
			return errEventIdentity
		}
		if !kept {
			line = bytes.Clone(line)
		}
		values = append(values, domain.EventRecord{Sequence: sequence, Type: header.Type, Data: line})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}
