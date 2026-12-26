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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// 對話專屬資料夾超過上限時不建立分支：複製期間其他工作無法開始，也不能只複製一部分。
	maxForkFiles = 20_000
	maxForkBytes = 512 << 20
)

var _ ports.SessionForker = (*SessionRepository)(nil)

// Fork 複製對話紀錄、已送給模型的圖片與對話專屬資料夾的檔案。計畫、還原檔案用的備份與用量屬於來源的
// 工作紀錄，不複製。
//
// 對話內容維持原樣：改寫文字會讓提示快取失效，也會讓上游拒收綁定內容的思考區塊。只更新對話 ID 與
// metadata 中的檔案位置；內容提到來源的資料夾時記在 SessionOrigin，由 Harness 以註記說明新位置。
func (r *SessionRepository) Fork(ctx context.Context, sourceID, messageID string, input domain.CreateSessionInput) (domain.Session, error) {
	source, err := r.Get(ctx, sourceID)
	if err != nil {
		return domain.Session{}, err
	}
	sourceDirectory, err := r.sessionDir(source.ID)
	if err != nil {
		return domain.Session{}, err
	}
	return r.create(ctx, source.AgentID, input, func(directory string, session *domain.Session) error {
		if err := copyRegularFiles(ctx, filepath.Join(sourceDirectory, "workspace"), filepath.Join(directory, "workspace")); err != nil {
			return fmt.Errorf("copy session workspace: %w", err)
		}
		if err := copyRegularFiles(ctx, filepath.Join(sourceDirectory, imageDirectory), filepath.Join(directory, imageDirectory)); err != nil {
			return fmt.Errorf("copy session images: %w", err)
		}
		copier := transcriptCopier{from: source, to: *session, messageID: messageID, roots: previousRoots(source)}
		if err := copier.copy(ctx, filepath.Join(sourceDirectory, sessionEntriesFile), filepath.Join(directory, sessionEntriesFile)); err != nil {
			return fmt.Errorf("copy session transcript: %w", err)
		}
		if messageID != "" && !copier.found {
			return fmt.Errorf("%w: message %q is not part of this session", domain.ErrNotFound, messageID)
		}
		session.Metadata[domain.SessionMetadataForkedFrom] = domain.SessionOrigin{SessionID: source.ID, MessageID: messageID, WorkspaceRoots: copier.mentioned}
		return nil
	})
}

// previousRoots 是來源對話的資料夾，以及它自己分支而來時提到的更早的資料夾。
func previousRoots(source domain.Session) []string {
	var origin domain.SessionOrigin
	if data, err := json.Marshal(source.Metadata[domain.SessionMetadataForkedFrom]); err == nil {
		_ = json.Unmarshal(data, &origin)
	}
	roots := origin.WorkspaceRoots
	if root, _ := source.Metadata["workspace_root"].(string); root != "" {
		roots = append(roots, root)
	}
	return roots
}

type transcriptCopier struct {
	from, to  domain.Session
	messageID string
	roots     []string
	found     bool
	mentioned []string
}

var errForkComplete = errors.New("fork complete")

// copy 逐行處理，不把整份紀錄放進記憶體。找到 messageID 之後，下一次工作開始前就是結尾：
// 只複製到一半的工作會留下沒有結果的工具呼叫。
func (c *transcriptCopier) copy(ctx context.Context, source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	writer := bufio.NewWriterSize(output, maxLineBuffer)
	patterns := make([][]byte, len(c.roots))
	for index, root := range c.roots {
		encoded, _ := json.Marshal(root)
		patterns[index] = bytes.Trim(encoded, `"`)
	}
	remaining := c.roots
	err = readJSONLines(ctx, input, func(line []byte) error {
		// 不使用 decodeEntry：它會略去只供顯示的思考內容。
		var entry domain.SessionEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("decode session entry: %w", err)
		}
		if c.found && entry.Type == domain.SessionEntryOperationStarted {
			return errForkComplete
		}
		if entry.Message != nil && entry.Message.ID == c.messageID && c.messageID != "" {
			c.found = true
		}
		for index := 0; index < len(remaining); index++ {
			if bytes.Contains(line, patterns[index]) {
				c.mentioned = append(c.mentioned, remaining[index])
				remaining = append(remaining[:index:index], remaining[index+1:]...)
				patterns = append(patterns[:index:index], patterns[index+1:]...)
				index--
			}
		}
		encoded, err := json.Marshal(c.relocate(entry))
		if err != nil {
			return fmt.Errorf("encode session entry: %w", err)
		}
		_, err = writer.Write(append(encoded, '\n'))
		return err
	})
	if errors.Is(err, errForkComplete) {
		err = nil
	}
	return errors.Join(err, writer.Flush(), output.Sync(), output.Close())
}

func (c *transcriptCopier) relocate(entry domain.SessionEntry) domain.SessionEntry {
	entry.SessionID = c.to.ID
	entry.Data, _ = c.moved(entry.Data).(map[string]any)
	if entry.Message != nil {
		entry.Message.SessionID = c.to.ID
		entry.Message.Metadata, _ = c.moved(entry.Message.Metadata).(map[string]any)
	}
	return entry
}

// moved 把來源對話的 ID 與資料夾換成新的；其他文字不變。entry 剛從檔案解碼，可以直接修改。
func (c *transcriptCopier) moved(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, item := range value {
			value[key] = c.moved(item)
		}
	case []any:
		for index, item := range value {
			value[index] = c.moved(item)
		}
	case string:
		if value == c.from.ID {
			return c.to.ID
		}
		from, _ := c.from.Metadata["workspace_root"].(string)
		to, _ := c.to.Metadata["workspace_root"].(string)
		if rest, inside := strings.CutPrefix(value, from); inside && from != "" && (rest == "" || os.IsPathSeparator(rest[0])) {
			return to + rest
		}
	}
	return value
}

// copyRegularFiles 複製目錄與一般檔案。符號連結可能指向資料夾以外，裝置與管線無法複製，都略過。
func copyRegularFiles(ctx context.Context, source, target string) error {
	from, err := os.OpenRoot(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer from.Close()
	if err := os.MkdirAll(target, 0o750); err != nil {
		return err
	}
	to, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer to.Close()
	files, size := 0, int64(0)
	return fs.WalkDir(from.FS(), ".", func(path string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.IsDir() {
			if path == "." {
				return nil
			}
			return to.Mkdir(filepath.FromSlash(path), 0o750)
		}
		if !item.Type().IsRegular() {
			return nil
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		if files, size = files+1, size+info.Size(); files > maxForkFiles || size > maxForkBytes {
			return fmt.Errorf("%w: the session workspace exceeds %d files or %d MB", domain.ErrInvalidInput, maxForkFiles, maxForkBytes>>20)
		}
		return copyRegularFile(from, to, filepath.FromSlash(path), info)
	})
}

func copyRegularFile(from, to *os.Root, name string, info fs.FileInfo) error {
	input, err := from.Open(name)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := to.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(output, input)
	return errors.Join(err, output.Close(), to.Chtimes(name, info.ModTime(), info.ModTime()))
}
