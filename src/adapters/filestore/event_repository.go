package filestore

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

var _ ports.RunEventRepository = (*RunEventRepository)(nil)

type RunEventRepository struct {
	root string

	roots atomic.Pointer[ProjectRoots]

	mu      sync.Mutex
	locks   [64]sync.RWMutex
	indexes indexCache[*eventOffsetIndex]
	// streams 是各 Run 串流期間沿用的檔案，由該 Run 的分片鎖保護內容、mu 保護 map。
	// 只在連續的片段之間保留；下一筆需要落盤的事件寫完就關閉。
	streams map[string]*os.File
	// syncFile 只供測試觀察落盤時機；nil 使用 (*os.File).Sync。
	syncFile func(*os.File) error
}

// deferredSync 判斷事件能否不等待落盤就回報成功。只適用於沒有獨有內容的事件：
// 串流片段會由後面的 message.end 或 tool.execution.end 完整記錄一次，
// turn.start、turn.end、message.start 只是標記，turn.usage 的數字也在 message.end 裡，
// tool.execution.start、tool.execution.end 與工具、使用者訊息的 message.end 則已先寫入 transcript 並落盤。
// agent.start 與 agent.end 的內容同樣在 transcript 的操作紀錄裡。
// agent.progress 是當下的畫面提示，tools.retrieved 只有兩個數量；過了那一刻就不再需要。
// 模型回覆的 message.end 也在寫入 transcript 之後才送出；只有帶思考內容時才逐筆落盤，因為 transcript 不保存思考。
//
// 這些事件仍立即寫入檔案，程序當機不會遺失；下一筆其他事件的 Sync 會連同它們
// 一起落盤，順序不變。斷電最多少掉最後一筆已落盤事件之後的片段與標記。
//
// 一次回覆可能有數百個片段；逐筆 Sync 在外接磁碟上每筆約 20ms，會直接拖慢串流。
func deferredSync(event domain.Event) bool {
	switch event.Type {
	case "message.delta", "message.thinking_delta", "tool_call.delta", "tool.execution.update",
		"turn.start", "turn.end", "message.start", "turn.usage", "tool.execution.start", "tool.execution.end",
		"agent.start", "agent.end", "agent.progress", "tools.retrieved":
		return true
	case "message.end":
		message, ok := event.Payload["message"].(domain.Message)
		return ok && (message.Role == "tool" || message.Role == "user" || message.Role == "assistant" && message.Reasoning == "")
	}
	return false
}

func (r *RunEventRepository) sync(file *os.File) error {
	if r.syncFile != nil {
		return r.syncFile(file)
	}
	return file.Sync()
}

// takeStream 取出沿用中的檔案；呼叫端持有該 Run 的分片鎖，並負責放回或關閉。
func (r *RunEventRepository) takeStream(runID string) *os.File {
	r.mu.Lock()
	defer r.mu.Unlock()
	file := r.streams[runID]
	delete(r.streams, runID)
	return file
}

func (r *RunEventRepository) closeStream(runID string) {
	if file := r.takeStream(runID); file != nil {
		_ = file.Close()
	}
}

// lineBuffers 重複使用編碼緩衝；超過 maxLineBuffer 的不留下，避免一筆大型結果長期占用記憶體。
var lineBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func keepLineBuffer(buffer *bytes.Buffer) {
	if buffer.Cap() <= maxLineBuffer {
		lineBuffers.Put(buffer)
	}
}

// encodeEventLine 回傳含換行、大小剛好的一行，內容與 json.Marshal 相同。
func encodeEventLine(event domain.Event) ([]byte, error) {
	buffer := lineBuffers.Get().(*bytes.Buffer)
	buffer.Reset()
	defer keepLineBuffer(buffer)
	if err := json.NewEncoder(buffer).Encode(event); err != nil {
		return nil, err
	}
	return append(make([]byte, 0, buffer.Len()), buffer.Bytes()...), nil
}

func openEventLog(path string) (*os.File, error) {
	const flags = os.O_CREATE | os.O_APPEND | os.O_WRONLY
	file, err := os.OpenFile(path, flags, 0o640)
	if errors.Is(err, os.ErrNotExist) {
		// 建構時只建得了預設根的目錄；RAM disk 可能是之後才掛上來的，所以缺少時補建。
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("create run event store: %w", err)
		}
		file, err = os.OpenFile(path, flags, 0o640)
	}
	if err != nil {
		return nil, fmt.Errorf("open run event log: %w", err)
	}
	return file, nil
}

func NewRunEventRepository(dataDir string) (*RunEventRepository, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, fmt.Errorf("%w: data directory is required", domain.ErrInvalidInput)
	}
	root := filepath.Join(dataDir, "runs", "events")
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("create run event store: %w", err)
	}
	return &RunEventRepository{root: root}, nil
}

// SetProjectRoots 讓事件檔跟著所屬專案走。
//
// 事件檔是 run 期間的逐筆完整紀錄（含工具輸入與模型輸出），單檔可達數 MB，
// 而且沒有記憶體快取——不分流的話，隔離對話最詳細的內容反而全部留在硬碟上。
// 解析用 Run ID，見 domain.NewRunIDForSession。
func (r *RunEventRepository) SetProjectRoots(roots ProjectRoots) {
	if roots == nil {
		r.roots.Store(nil)
		return
	}
	r.roots.Store(&roots)
}

func (r *RunEventRepository) Append(ctx context.Context, event domain.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := r.eventPath(event.RunID)
	if err != nil {
		return err
	}
	if event.Sequence <= 0 || strings.TrimSpace(event.ID) == "" || strings.TrimSpace(event.Type) == "" {
		return fmt.Errorf("%w: event id, type and positive sequence are required", domain.ErrInvalidInput)
	}
	lock := r.runLock(event.RunID)
	lock.Lock()
	defer lock.Unlock()
	file := r.takeStream(event.RunID)
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()
	last, indexed, err := r.lastSequenceLocked(ctx, event.RunID, path, file)
	if err != nil {
		return err
	}
	if file != nil && !indexed {
		// 索引失效代表路徑上的檔案可能已被替換，不能繼續寫進先前開啟的那一份。
		_ = file.Close()
		file = nil
	}
	if event.Sequence != last+1 {
		return fmt.Errorf("%w: run %q event sequence must be %d, got %d", domain.ErrConflict, event.RunID, last+1, event.Sequence)
	}
	// 任何寫入／Sync 失敗都可能留下未知尾筆；下次必須重新掃描，不能沿用快取。
	written := false
	defer func() {
		if !written {
			r.mu.Lock()
			r.indexes.delete(event.RunID)
			r.mu.Unlock()
		}
	}()
	data, err := encodeEventLine(event)
	if err != nil {
		return fmt.Errorf("encode run event: %w", err)
	}
	if file == nil {
		if file, err = openEventLog(path); err != nil {
			return err
		}
	}
	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("append run event: %w", err)
	}
	deferred := deferredSync(event)
	if !deferred {
		if err := r.sync(file); err != nil {
			return fmt.Errorf("sync run event: %w", err)
		}
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !deferred {
		closing := file
		file = nil
		if err := closing.Close(); err != nil {
			return fmt.Errorf("close run event: %w", err)
		}
	}
	r.mu.Lock()
	if deferred {
		if r.streams == nil {
			r.streams = map[string]*os.File{}
		}
		r.streams[event.RunID] = file
		file = nil
	}
	index, _ := r.indexes.get(event.RunID)
	if index == nil && last == 0 {
		index = &eventOffsetIndex{ends: []int64{0}}
	}
	if index != nil && int64(len(index.ends)) == event.Sequence {
		index.ends = append(index.ends, info.Size())
		index.info = info
		index.remember(data[:len(data)-1], event.Type)
		r.indexes.set(event.RunID, index)
	} else {
		r.indexes.delete(event.RunID)
	}
	r.mu.Unlock()
	written = true
	return nil
}

func (r *RunEventRepository) List(ctx context.Context, runID string, afterSequence int64) ([]domain.Event, error) {
	values, _, err := r.list(ctx, runID, afterSequence, math.MaxInt)
	return values, err
}

func (r *RunEventRepository) ListPage(ctx context.Context, runID string, afterSequence int64, limit int) ([]domain.Event, bool, error) {
	values, last, err := r.list(ctx, runID, afterSequence, max(limit, 1))
	return values, err == nil && len(values) > 0 && values[len(values)-1].Sequence < last, err
}

// Last 只讀檔尾。末行不完整、無法解碼或不屬於這個 Run 時交由 List 完整驗證與修復。
func (r *RunEventRepository) Last(ctx context.Context, runID string) (domain.Event, bool, error) {
	if err := ctx.Err(); err != nil {
		return domain.Event{}, false, err
	}
	path, err := r.eventPath(runID)
	if err != nil {
		return domain.Event{}, false, err
	}
	lock := r.runLock(runID)
	lock.Lock()
	defer lock.Unlock()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return domain.Event{}, false, nil
	}
	if err != nil {
		return domain.Event{}, false, err
	}
	defer file.Close()
	line, err := lastCompleteLine(file)
	if err != nil {
		return domain.Event{}, false, err
	}
	var event domain.Event
	if len(line) == 0 || json.Unmarshal(line, &event) != nil || event.RunID != runID || event.ID == "" || event.Type == "" || event.Sequence < 1 {
		return domain.Event{}, false, nil
	}
	return event, true, nil
}

// lastCompleteLine 從檔尾往前讀；檔案不是以換行結束時回傳空值。
func lastCompleteLine(file *os.File) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	for length := int64(4096); ; length *= 4 {
		length = min(length, size)
		data := make([]byte, length)
		if _, err := file.ReadAt(data, size-length); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		body, complete := bytes.CutSuffix(data, []byte{'\n'})
		if !complete {
			return nil, nil
		}
		if start := bytes.LastIndexByte(body, '\n'); start >= 0 || length == size {
			return body[start+1:], nil
		}
	}
}

// list 回傳 afterSequence 之後最多 limit 筆，以及檔案目前的末筆序號。
func (r *RunEventRepository) list(ctx context.Context, runID string, afterSequence int64, limit int) ([]domain.Event, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	path, err := r.eventPath(runID)
	if err != nil {
		return nil, 0, err
	}
	lock := r.runLock(runID)
	lock.Lock()
	defer lock.Unlock()
	if index := r.validEventIndex(runID, path, nil); index != nil {
		values, err := readIndexedEvents(ctx, path, runID, afterSequence, limit, index)
		if err == nil || ctx.Err() != nil {
			return values, int64(len(index.ends) - 1), err
		}
		// 索引讀取異常時交回完整驗證／隔離路徑，不能繼續信任舊位移。
		r.mu.Lock()
		r.indexes.delete(runID)
		r.mu.Unlock()
	}
	values, last, err := r.readEventLogLocked(ctx, runID, path, afterSequence, limit)
	r.mu.Lock()
	if err != nil {
		// 發現中段損壞後不能讓 Append 以舊快取繼續寫入。
		r.indexes.delete(runID)
	}
	r.mu.Unlock()
	return values, last, err
}

// ListRecords 與 ListPage 相同，但原樣回傳寫入時的 JSON，不解碼本文。
func (r *RunEventRepository) ListRecords(ctx context.Context, runID string, afterSequence int64, limit int) ([]domain.EventRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	path, err := r.eventPath(runID)
	if err != nil {
		return nil, false, err
	}
	lock := r.runLock(runID)
	lock.Lock()
	defer lock.Unlock()
	index := r.validEventIndex(runID, path, nil)
	if index == nil {
		// 完整驗證、修復尾筆並重建索引。
		if _, _, err := r.readEventLogLocked(ctx, runID, path, 0, 0); err != nil {
			return nil, false, err
		}
		if index = r.validEventIndex(runID, path, nil); index == nil {
			return []domain.EventRecord{}, false, nil // 還沒有事件檔
		}
	}
	values, err := readIndexedRecords(ctx, path, runID, afterSequence, max(limit, 1), index)
	if err != nil {
		r.mu.Lock()
		r.indexes.delete(runID)
		r.mu.Unlock()
		return nil, false, err
	}
	return values, len(values) > 0 && values[len(values)-1].Sequence < int64(len(index.ends)-1), nil
}

// lastSequenceLocked 回傳最後序號，以及它是否直接來自仍有效的索引。held 是沿用中的檔案。
func (r *RunEventRepository) lastSequenceLocked(ctx context.Context, runID, path string, held *os.File) (int64, bool, error) {
	if index := r.validEventIndex(runID, path, held); index != nil {
		return int64(len(index.ends) - 1), true, nil
	}
	_, last, err := r.readEventLogLocked(ctx, runID, path, 0, 0)
	if err != nil {
		return 0, false, err
	}
	return last, false, nil
}

// 逐行驗證，只修復缺少換行且 JSON 未完成（或仍是 NUL）的最後一筆。中段錯誤與序號異常不能跳過。
func (r *RunEventRepository) readEventLogLocked(ctx context.Context, runID, path string, after int64, limit int) ([]domain.Event, int64, error) {
	r.mu.Lock()
	r.indexes.delete(runID)
	r.mu.Unlock()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return []domain.Event{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	values := []domain.Event{}
	ends := []int64{0}
	var offset, last int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, last, err
		}
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, last, readErr
		}
		if len(bytes.TrimSpace(line)) == 0 {
			if errors.Is(readErr, io.EOF) {
				break
			}
			offset += int64(len(line))
			continue
		}
		var event domain.Event
		decodeErr := json.Unmarshal(line, &event)
		if decodeErr != nil {
			var probe domain.Event
			tailErr := json.NewDecoder(bytes.NewReader(line)).Decode(&probe)
			// 斷電時，尚未落盤的片段可能只留下檔案長度而內容為 NUL。合法 JSON 不含 NUL，
			// 這種尾段與寫到一半的尾筆一樣可以安全截掉。
			if errors.Is(readErr, io.EOF) && (errors.Is(tailErr, io.ErrUnexpectedEOF) || bytes.IndexByte(line, 0) >= 0) {
				if err := repairEventTail(path, offset, false); err != nil {
					return nil, last, err
				}
				break
			}
			return nil, last, fmt.Errorf("run %s 的事件紀錄在位移 %d 損壞，已隔離讀寫，原檔保持不變", runID, offset)
		}
		if event.RunID != runID || event.ID == "" || event.Type == "" || event.Sequence != last+1 {
			return nil, last, fmt.Errorf("run %s 的事件身分或序號在位移 %d 不一致，原檔保持不變", runID, offset)
		}
		last = event.Sequence
		ends = append(ends, offset+int64(len(line)))
		if event.Sequence > after && len(values) < limit {
			values = append(values, event)
		}
		offset += int64(len(line))
		if errors.Is(readErr, io.EOF) {
			if err := repairEventTail(path, offset, true); err != nil {
				return nil, last, err
			}
			break
		}
	}
	if info, err := os.Stat(path); err == nil {
		// 尾筆修復可能補上換行，最後位移使用修復後的實際長度。
		ends[len(ends)-1] = info.Size()
		r.mu.Lock()
		r.indexes.set(runID, &eventOffsetIndex{info: info, ends: ends})
		r.mu.Unlock()
	}
	return values, last, nil
}

// 同目錄備份可隨 ProjectRoots 留在 RAM，不把隔離資料複製到持久儲存。
func repairEventTail(path string, offset int64, appendNewline bool) error {
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()
	backupPath := path + ".recovery-" + domain.NewID("tail") + ".bak"
	backup, err := os.OpenFile(backupPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(backup, source)
	syncErr := backup.Sync()
	closeErr := backup.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	if appendNewline {
		_, err = file.WriteAt([]byte{'\n'}, offset)
	} else {
		err = file.Truncate(offset)
	}
	if err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	slog.Warn("已備份並修復事件尾筆", "backup_path", backupPath, "valid_bytes", offset)
	return nil
}

// ListRunIDs 回傳預設根的事件目錄裡目前有檔案的所有 run ID。
//
// 清理時需要看到磁碟上真正有什麼：只比對 run 紀錄會漏掉孤兒檔（run 紀錄已淘汰、
// 事件檔還在），那正是佔空間的大宗。
//
// 刻意不掃 RAM disk：那裡的事件檔會隨磁碟卸載一起消失，不需要也不該被當成
// 孤兒清理——磁碟還掛著就代表那個專案還在用。
func (r *RunEventRepository) ListRunIDs() ([]string, error) {
	entries, err := os.ReadDir(r.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read run event store: %w", err)
	}
	values := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		values = append(values, strings.TrimSuffix(entry.Name(), ".jsonl"))
	}
	return values, nil
}

// Delete 移除單一 run 的事件檔。
//
// 事件檔是 run 期間的完整逐筆紀錄，單檔可以到好幾 MB；run 被淘汰之後就沒有讀取
// 路徑，留著只是佔磁碟。找不到檔案視為已完成，不算錯誤。
func (r *RunEventRepository) Delete(runID string) error {
	path, err := r.eventPath(runID)
	if err != nil {
		return err
	}
	lock := r.runLock(runID)
	lock.Lock()
	defer lock.Unlock()
	return r.deleteLocked(runID, path)
}

func (r *RunEventRepository) deleteLocked(runID, path string) error {
	r.closeStream(runID) // Windows 無法刪除仍開啟的檔案。
	removeErr := os.Remove(path)
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return fmt.Errorf("delete run events: %w", removeErr)
	}
	r.mu.Lock()
	r.indexes.delete(runID)
	// 固定分片鎖不隨事件刪除而換身分，也不隨歷史 Run 數量無限成長。
	r.mu.Unlock()
	return nil
}

// DeleteSession 不能只依賴 Run 清單，否則已淘汰明細的事件會留在磁碟上。
// 第一筆事件就帶有 Session ID；持有同一把事件鎖直到刪除，避免讀取與清理交錯。
func (r *RunEventRepository) DeleteSession(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("%w: session id is required", domain.ErrInvalidInput)
	}
	root, err := r.eventRoot(sessionID)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		runID := strings.TrimSuffix(entry.Name(), ".jsonl")
		path := filepath.Join(root, entry.Name())
		if err := r.deleteSessionEventFile(runID, path, sessionID); err != nil {
			return err
		}
	}
	return nil
}

func (r *RunEventRepository) deleteSessionEventFile(runID, path, sessionID string) error {
	lock := r.runLock(runID)
	lock.Lock()
	defer lock.Unlock()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var header struct {
		SessionID string `json:"session_id"`
	}
	decodeErr := json.NewDecoder(bufio.NewReader(file)).Decode(&header)
	closeErr := file.Close()
	if decodeErr != nil {
		return fmt.Errorf("cannot identify session of event file %s: %w", runID, decodeErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if header.SessionID != sessionID {
		return nil
	}
	return r.deleteLocked(runID, path)
}

func (r *RunEventRepository) eventPath(runID string) (string, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" || runID == "." || runID == ".." || filepath.Base(runID) != runID || strings.ContainsAny(runID, `/\\`) {
		return "", fmt.Errorf("%w: invalid run id", domain.ErrInvalidInput)
	}
	root, err := r.eventRoot(runID)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, runID+".jsonl"), nil
}

// eventRoot 回傳指定 run 的事件目錄。
//
// 磁碟不在時回傳錯誤而不是退回 dataDir，理由見 resolveVolatileRoot。
func (r *RunEventRepository) eventRoot(runID string) (string, error) {
	root, routed, err := resolveVolatileRoot(&r.roots, runID, r.root)
	if err != nil {
		return "", err
	}
	if !routed {
		return root, nil
	}
	return filepath.Join(root, "runs", "events"), nil
}

func (r *RunEventRepository) runLock(runID string) *sync.RWMutex {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(runID))
	return &r.locks[hash.Sum32()%uint32(len(r.locks))]
}
