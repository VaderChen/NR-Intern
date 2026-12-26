package filestore

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

var _ ports.TranscriptVisitor = (*SessionRepository)(nil)

// visitBatchBytes 是走訪時一次讀入的量；單筆超過時仍會完整讀取那一筆。
const visitBatchBytes = 256 << 10

// errNoIndex 表示無法只憑索引決定範圍，要改讀整份內容。
var errNoIndex = errors.New("session transcript index is unavailable")

// lineSpan 是一行在 transcript 裡的範圍。
type lineSpan struct{ start, end int64 }

// VisitMessages 走訪與 ListMessages 相同的訊息，但只在記憶體保留目前讀到的一段。
func (r *SessionRepository) VisitMessages(ctx context.Context, sessionID, containing string, visit func(domain.Message) error) error {
	filter := newTextFilter(containing)
	if filter != nil {
		if skip, err := r.skipTranscript(ctx, sessionID, filter); err != nil || skip {
			return err
		}
	}
	return r.visitTranscript(ctx, sessionID, r.messageSpansLocked, func(line []byte) error {
		if filter != nil && !filter.mayContain(line) {
			return nil
		}
		entry, err := decodeEntry(line)
		if err != nil || entry.Message == nil {
			return err
		}
		return visit(*entry.Message)
	}, func() error {
		messages, err := r.ListMessages(ctx, sessionID)
		if err != nil {
			return err
		}
		for _, message := range messages {
			if err := visit(message); err != nil {
				return err
			}
		}
		return nil
	})
}

// skipTranscript 判斷整個對話是否一定沒有搜尋文字。搜尋所有對話時絕大多數都不符合，
// 掃一遍原文就能排除，不必為它們建立索引或逐筆解碼。
func (r *SessionRepository) skipTranscript(ctx context.Context, sessionID string, filter *textFilter) (bool, error) {
	if err := r.requireSession(ctx, sessionID); err != nil {
		return false, err
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return false, err
	}
	found, err := filter.fileMayContain(filepath.Join(directory, sessionEntriesFile))
	return err == nil && !found, err
}

// VisitEntries 走訪與 ListEntries 相同的紀錄，但只在記憶體保留目前讀到的一段。
func (r *SessionRepository) VisitEntries(ctx context.Context, sessionID string, visit func(domain.SessionEntry) error) error {
	return r.visitTranscript(ctx, sessionID, func(_ context.Context, _ string, index *entryIndex) ([]lineSpan, error) {
		spans := make([]lineSpan, len(index.records))
		for position := range index.records {
			spans[position] = index.span(position)
		}
		return spans, nil
	}, func(line []byte) error {
		entry, err := decodeEntry(line)
		if err != nil {
			return err
		}
		return visit(entry)
	}, func() error {
		entries, err := r.ListEntries(ctx, sessionID)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := visit(entry); err != nil {
				return err
			}
		}
		return nil
	})
}

// visitTranscript 先決定要讀的範圍，再分段讀取。只在讀檔時持有鎖：visit 可能在等待網路，
// 期間不能擋住同一個對話的寫入。transcript 只會追加，因此先前算好的範圍一直有效。
// 索引無法使用時改由 fallback 讀取整份內容。
func (r *SessionRepository) visitTranscript(ctx context.Context, sessionID string,
	choose func(context.Context, string, *entryIndex) ([]lineSpan, error), visit func([]byte) error, fallback func() error) error {
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return err
	}
	path := filepath.Join(directory, sessionEntriesFile)
	lock := r.sessionLock(sessionID)
	spans, info, err := func() ([]lineSpan, os.FileInfo, error) {
		lock.Lock()
		defer lock.Unlock()
		if err := r.requireSession(ctx, sessionID); err != nil {
			return nil, nil, err
		}
		index, err := r.entryIndexFor(ctx, sessionID, path)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", errNoIndex, err)
		}
		spans, err := choose(ctx, path, index)
		return spans, index.info, err
	}()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, errNoIndex) {
			return fallback()
		}
		return err
	}
	var buffer []byte
	for len(spans) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		count := 1
		for size := spans[0].end - spans[0].start; count < len(spans); count++ {
			if size += spans[count].end - spans[count].start; size > visitBatchBytes {
				break
			}
		}
		if buffer, err = r.readSpans(sessionID, path, info, spans[:count], buffer[:0]); err != nil {
			return err
		}
		offset := int64(0)
		for _, span := range spans[:count] {
			end := offset + span.end - span.start
			if err := visit(buffer[offset:end:end]); err != nil {
				return err
			}
			offset = end
		}
		spans = spans[count:]
	}
	return nil
}

// readSpans 把各段內容依序接在 buffer 後面；相鄰的段落合併成一次讀取。
func (r *SessionRepository) readSpans(sessionID, path string, info os.FileInfo, spans []lineSpan, buffer []byte) ([]byte, error) {
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	file, err := os.Open(path)
	if err != nil {
		return buffer, fmt.Errorf("open session transcript: %w", err)
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil {
		return buffer, fmt.Errorf("stat opened session transcript: %w", err)
	}
	if !os.SameFile(info, current) || current.Size() < info.Size() {
		return buffer, fmt.Errorf("session transcript changed while reading")
	}
	for first := 0; first < len(spans); {
		last := first
		for last+1 < len(spans) && spans[last+1].start == spans[last].end {
			last++
		}
		start, size := len(buffer), int(spans[last].end-spans[first].start)
		if need := start + size; need > cap(buffer) {
			buffer = append(make([]byte, 0, max(need, 2*cap(buffer))), buffer...)
		}
		buffer = buffer[:start+size]
		// 範圍在檔案長度之內，讀不滿就是錯誤，包含 io.EOF。
		if count, err := file.ReadAt(buffer[start:], spans[first].start); count < size {
			return buffer, fmt.Errorf("read session transcript: %w", err)
		}
		first = last + 1
	}
	return buffer, nil
}

func (index *entryIndex) span(position int) lineSpan {
	end := index.size
	if position+1 < len(index.records) {
		end = index.records[position+1].offset
	}
	return lineSpan{start: index.records[position].offset, end: end}
}

// messageSpansLocked 找出仍屬於對話的訊息，規則與 listMessagesLocked 相同：撤回紀錄把訊息截到指定的那一則之前。
// 只需要讀撤回紀錄與被撤回的使用者訊息，不必讀其他內容。
func (r *SessionRepository) messageSpansLocked(ctx context.Context, path string, index *entryIndex) ([]lineSpan, error) {
	message, known := index.kind(domain.SessionEntryMessage)
	if !known {
		return nil, nil
	}
	retracted, hasRetracted := index.kind(domain.SessionEntryMessagesRetracted)
	live := make([]int, 0, len(index.records))
	var file *os.File
	for position, record := range index.records {
		if record.kind == message {
			live = append(live, position)
			continue
		}
		if !hasRetracted || record.kind != retracted {
			continue
		}
		if file == nil {
			opened, err := os.Open(path)
			if err != nil {
				return nil, fmt.Errorf("open session transcript: %w", err)
			}
			defer opened.Close()
			file = opened
		}
		entry, err := readSpanEntry(ctx, file, index.span(position))
		if err != nil {
			return nil, err
		}
		from := domain.RetractedFromMessageID(entry)
		if from == "" {
			continue
		}
		found := -1
		for candidate := len(live) - 1; candidate >= 0 && found < 0; candidate-- {
			if !index.records[live[candidate]].user {
				continue
			}
			if entry, err = readSpanEntry(ctx, file, index.span(live[candidate])); err != nil {
				return nil, err
			}
			if entry.Message != nil && entry.Message.ID == from {
				found = candidate
			}
		}
		if found < 0 {
			// 不是使用者訊息，或不在對話裡；交給完整讀取判斷。
			return nil, fmt.Errorf("%w: retracted message is not a user message", errNoIndex)
		}
		live = live[:found]
	}
	spans := make([]lineSpan, len(live))
	for i, position := range live {
		spans[i] = index.span(position)
	}
	return spans, nil
}

func readSpanEntry(ctx context.Context, file *os.File, span lineSpan) (domain.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return domain.SessionEntry{}, err
	}
	line := make([]byte, span.end-span.start)
	if count, err := file.ReadAt(line, span.start); count < len(line) {
		return domain.SessionEntry{}, fmt.Errorf("read session transcript: %w", err)
	}
	return decodeEntry(line)
}
