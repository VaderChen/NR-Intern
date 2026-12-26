package filestore

import (
	"AgenticService/src/domain"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
)

const runFileVersion = 2

// writeRunFile 逐筆寫出，不在記憶體組出整份內容；歷史到達上限時檔案可達數 MB。
// 每筆一行，方便直接查看與比對。平時的變更寫入異動檔，見 run_journal.go。
//
// revision 每次重寫都不同，供異動檔辨識；舊版本會忽略這個欄位。stored 提供可以原樣搬移的內容，回傳 nil 時
// 改為編碼 runs 裡的值。回傳每個 Run 在檔案中的位置。
func writeRunFile(target io.Writer, revision string, runs map[string]domain.Run, usage map[string]runUsageSnapshot, stored func(id string) ([]byte, error)) (map[string]runPlace, error) {
	counter := &countingWriter{target: target}
	writer := bufio.NewWriterSize(counter, 32<<10)
	encoder := json.NewEncoder(writer)
	fmt.Fprintf(writer, `{"version":%d,"revision":%q,"runs":`, runFileVersion, revision)
	places := make(map[string]runPlace, len(runs))
	err := writeRunFileMap(writer, runs, persistedRun, func(id string, run domain.Run) error {
		start := counter.written + int64(writer.Buffered())
		raw, err := stored(id)
		if err != nil {
			return err
		}
		if raw != nil {
			writer.Write(raw)
			writer.WriteByte('\n')
		} else if err := encoder.Encode(run); err != nil {
			return err
		}
		places[id] = runPlace{offset: start, length: int(counter.written + int64(writer.Buffered()) - start)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	writer.WriteString(`,"usage":`)
	err = writeRunFileMap(writer, usage, func(value runUsageSnapshot) (runUsageSnapshot, bool) {
		return value, domain.EphemeralProjectCodeFromID(value.SessionID) == ""
	}, func(_ string, value runUsageSnapshot) error { return encoder.Encode(value) })
	if err != nil {
		return nil, err
	}
	writer.WriteString("}\n")
	// bufio 會記住先前的寫入失敗，這裡一併回報。
	return places, writer.Flush()
}

type countingWriter struct {
	target  io.Writer
	written int64
}

func (w *countingWriter) Write(data []byte) (int, error) {
	count, err := w.target.Write(data)
	w.written += int64(count)
	return count, err
}

// persistedRun 回傳要寫入檔案的內容；false 代表只留在記憶體。
//
// 記憶體隔離對話不寫入。runs.json 是單一檔案，沒辦法像 session 那樣按根目錄
// 分流；而 Run.Input 存的是使用者提問原文，正是這個功能最不想留在硬碟上的東西。留在記憶體裡
// 不影響本次執行期間的任何讀取，程序結束就消失，與 RAM disk 上的對話一致。
//
// 思考內容只保留到程序結束，與對話紀錄相同；續接狀態以對話紀錄為準。
func persistedRun(run domain.Run) (domain.Run, bool) {
	if volatileRun(run) {
		return run, false
	}
	if run.Result != nil && (run.Result.Message.Reasoning != "" || run.Result.Message.Continuation != nil) {
		result := *run.Result
		result.Message = result.Message.WithoutContinuation()
		result.Message.Reasoning = ""
		run.Result = &result
	}
	return run, true
}

func writeRunFileMap[T any](writer *bufio.Writer, values map[string]T, persisted func(T) (T, bool), write func(string, T) error) error {
	ids := make([]string, 0, len(values))
	for id, value := range values {
		if _, ok := persisted(value); ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	separator := "{\n"
	for _, id := range ids {
		key, err := json.Marshal(id)
		if err != nil {
			return err
		}
		writer.WriteString(separator)
		writer.Write(key)
		writer.WriteByte(':')
		value, _ := persisted(values[id])
		if err := write(id, value); err != nil {
			return err
		}
		separator = ","
	}
	if len(ids) == 0 {
		writer.WriteByte('{')
	}
	return writer.WriteByte('}')
}

func createRunFile(path, revision string, runs map[string]domain.Run, usage map[string]runUsageSnapshot, stored func(id string) ([]byte, error)) (map[string]runPlace, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return nil, err
	}
	places, err := writeRunFile(file, revision, runs, usage, stored)
	return places, errors.Join(err, file.Close())
}

// readRunFile 逐筆解碼並交給 add，記憶體只需容納最大的一筆，不必同時持有整份內容。
func readRunFile(source io.Reader, add func(id string, run domain.Run, place runPlace), usage map[string]runUsageSnapshot) (revision string, err error) {
	decoder := json.NewDecoder(source)
	err = decodeObject(decoder, func(key string) error {
		switch key {
		case "runs":
			return decodeObject(decoder, func(id string) error {
				start := decoder.InputOffset()
				var run domain.Run
				if err := decoder.Decode(&run); err != nil {
					return err
				}
				add(id, run, runPlace{offset: start, length: int(decoder.InputOffset() - start)})
				return nil
			})
		case "usage":
			return decodeObject(decoder, func(id string) error {
				var value runUsageSnapshot
				if err := decoder.Decode(&value); err != nil {
					return err
				}
				usage[id] = value
				return nil
			})
		default:
			var value any
			err := decoder.Decode(&value)
			if key == "revision" {
				revision, _ = value.(string)
			}
			return err
		}
	})
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return "", err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("unexpected content after the run store")
	}
	return revision, nil
}

// decodeObject 走訪物件的每個欄位；null 視為空物件，與 json.Unmarshal 一致。
func decodeObject(decoder *json.Decoder, field func(key string) error) error {
	token, err := decoder.Token()
	if err != nil || token == nil {
		return err
	}
	if token != json.Delim('{') {
		return fmt.Errorf("expected an object, got %v", token)
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		name, _ := key.(string)
		if err := field(name); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}
