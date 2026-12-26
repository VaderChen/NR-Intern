package filestore

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FileHistoryDirectory 是保存內容在 Session 目錄下的名稱；備份據此略過。
const FileHistoryDirectory = "file-history"

const (
	fileHistoryRecords = "records.jsonl"
	restoreIDPrefix    = "restore"

	unfinishedContentPrefix = ".content-"

	// 單一檔案與單一對話保存的上限；RAM disk 容量小，採用較低的上限。
	maxSavedFileBytes         = 32 << 20
	maxSavedSessionBytes      = 256 << 20
	maxSavedFileBytesRAM      = 2 << 20
	maxSavedSessionBytesRAM   = 16 << 20
	maxCachedFileHistories    = 32
	maxFileHistoryRecordBytes = 1 << 20
)

var _ ports.FileHistory = (*FileHistoryRepository)(nil)

// FileHistoryRepository 把工具改動前的檔案內容存在 Session 目錄下，以 SHA-256 命名；刪除對話時一併移除。
//
// 每個 Run 對同一個檔案只在第一次改動前保存一份，之後只記錄寫入後的雜湊值，用來判斷檔案有沒有再被其他程式
// 改過。內容沒有另外等待落盤，斷電時可能不完整；還原前會核對雜湊值，不符時視為沒有保存。
type FileHistoryRepository struct {
	sessionsRoot string
	roots        atomic.Pointer[ProjectRoots]
	disabled     atomic.Bool

	mu     sync.Mutex
	states map[string]*fileHistoryState
}

// fileRecord 是一次寫入。Before 只出現在該 Run 第一次改動這個檔案時。
type fileRecord struct {
	Run    string       `json:"run,omitempty"`
	Path   string       `json:"path,omitempty"`
	At     time.Time    `json:"at"`
	Before *savedFile   `json:"before,omitempty"`
	After  string       `json:"after,omitempty"` // 寫入後的 SHA-256；空白代表檔案已移除。
	Marker recordMarker `json:"marker,omitempty"`
}

type recordMarker string

// restoredReported 之前的還原都已告知模型。
const restoredReported recordMarker = "restored_reported"

type savedFile struct {
	Exists bool        `json:"exists"`
	Hash   string      `json:"hash,omitempty"` // 空白代表檔案存在但沒有保存內容。
	Size   int64       `json:"size,omitempty"`
	Mode   os.FileMode `json:"mode,omitempty"`
}

// contentHash 與 fileRecord.After 可直接比較；沒有保存內容時無法得知，回傳不會相符的值。
func (f savedFile) contentHash() string {
	if f.Exists && f.Hash == "" {
		return "unknown"
	}
	return f.Hash
}

// fileHistoryState 是一個對話目前的狀態，避免每次寫入都重讀紀錄。
type fileHistoryState struct {
	directory          string
	fileLimit, maximum int64
	run                string
	seen               map[string]struct{} // 這個 Run 已保存過原本內容的檔案。
	stored             int64
	restored           []string // 尚未告知模型的還原。
}

func NewFileHistoryRepository(dataDir string) (*FileHistoryRepository, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, fmt.Errorf("%w: data directory is required", domain.ErrInvalidInput)
	}
	return &FileHistoryRepository{sessionsRoot: filepath.Join(dataDir, "sessions"), states: map[string]*fileHistoryState{}}, nil
}

// SetProjectRoots 讓保存的內容跟著所屬 Session 走；隔離專案的檔案只能留在 RAM disk。
func (r *FileHistoryRepository) SetProjectRoots(roots ProjectRoots) {
	if roots == nil {
		r.roots.Store(nil)
		return
	}
	r.roots.Store(&roots)
}

// SetEnabled 切換是否保存新的內容；停用後仍可還原先前保存的檔案。
func (r *FileHistoryRepository) SetEnabled(enabled bool) { r.disabled.Store(!enabled) }

func (r *FileHistoryRepository) BeforeWrite(_ context.Context, sessionID, runID, path string, next []byte) error {
	if r.disabled.Load() {
		return nil
	}
	if strings.TrimSpace(runID) == "" || !filepath.IsAbs(path) {
		return fmt.Errorf("%w: run and absolute path are required", domain.ErrInvalidInput)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.state(sessionID, true)
	if err != nil {
		return err
	}
	if state.run != runID {
		state.run, state.seen = runID, map[string]struct{}{}
	}
	record := fileRecord{Run: runID, Path: path, After: hashBytes(next)}
	if _, found := state.seen[path]; !found {
		saved, err := state.save(func() (*os.File, error) { return os.Open(path) })
		if err != nil {
			return err
		}
		record.Before = &saved
	}
	if err := state.append(record); err != nil {
		return err
	}
	state.seen[path] = struct{}{}
	return nil
}

func (r *FileHistoryRepository) TakeRestored(_ context.Context, sessionID string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.state(sessionID, false)
	if err != nil || state == nil || len(state.restored) == 0 {
		return nil, err
	}
	if err := state.append(fileRecord{Marker: restoredReported}); err != nil {
		return nil, err
	}
	restored := state.restored
	state.restored = nil
	return restored, nil
}

func (r *FileHistoryRepository) Restore(ctx context.Context, input domain.FileRestoreInput) (domain.FileRestore, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.state(input.SessionID, false)
	if err != nil {
		return domain.FileRestore{}, err
	}
	targets := []*restoreTarget{}
	if state != nil {
		if targets, err = state.targets(input.RunID); err != nil {
			return domain.FileRestore{}, err
		}
	}
	if len(targets) == 0 {
		return domain.FileRestore{}, fmt.Errorf("%w: 這次執行沒有可還原的檔案變更", domain.ErrNotFound)
	}
	result := domain.FileRestore{RunID: input.RunID, Files: make([]domain.FileRestoreItem, 0, len(targets))}
	if input.Apply {
		result.RestoreID = domain.NewID(restoreIDPrefix)
	}
	for _, target := range targets {
		if input.Apply && target.before != nil {
			state.touch(*target.before) // 保存目前的內容時可能移除較舊的內容，不可移除這次要寫回的。
		}
	}
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		result.Files = append(result.Files, state.restore(target, input, result.RestoreID))
	}
	return result, nil
}

// restoreTarget 是一個檔案要回到的內容，以及工具最後一次寫入的雜湊值。
type restoreTarget struct {
	path   string
	before *savedFile
	after  string
	// edited 代表兩次執行之間曾被其他程式改過；還原會連同那些修改一起蓋掉。
	edited bool
}

func (s *fileHistoryState) targets(runID string) ([]*restoreTarget, error) {
	var targets []*restoreTarget
	byPath, started := map[string]*restoreTarget{}, false
	err := s.records(func(record fileRecord) {
		if started = started || record.Run != "" && record.Run == runID; !started || record.Path == "" {
			return
		}
		target := byPath[record.Path]
		if target == nil {
			target = &restoreTarget{path: record.Path, before: record.Before}
			byPath[record.Path], targets = target, append(targets, target)
		} else if record.Before != nil && record.Before.contentHash() != target.after {
			target.edited = true
		}
		target.after = record.After
	})
	slices.SortStableFunc(targets, func(left, right *restoreTarget) int { return cmp.Compare(left.path, right.path) })
	return targets, err
}

func (s *fileHistoryState) restore(target *restoreTarget, input domain.FileRestoreInput, restoreID string) domain.FileRestoreItem {
	item := domain.FileRestoreItem{Path: target.path, Action: domain.FileRestoreWrite}
	finish := func(state, reason string) domain.FileRestoreItem {
		item.State, item.Reason = state, reason
		return item
	}
	if target.before == nil {
		return finish(domain.FileRestoreUnavailable, "沒有保存原本的內容")
	}
	if !target.before.Exists {
		item.Action = domain.FileRestoreRemove
	} else if target.before.Hash == "" {
		return finish(domain.FileRestoreUnavailable, "檔案過大，沒有保存原本的內容")
	} else if !s.holds(*target.before) {
		return finish(domain.FileRestoreUnavailable, "保存的內容已因容量上限移除")
	}
	// 以 os.Root 操作：路徑中途被換成連結時，也不會寫到工作目錄之外。
	root, name, err := openContainingRoot(input.Roots, target.path)
	if err != nil {
		return finish(domain.FileRestoreUnavailable, "不在這個對話目前的工作目錄")
	}
	defer root.Close()
	current, err := hashFile(root, name)
	if err != nil {
		return finish(domain.FileRestoreUnavailable, "目前的檔案無法讀取")
	}
	if current == target.before.Hash {
		return finish(domain.FileRestoreUnchanged, "")
	}
	if current != target.after || target.edited {
		if !input.IncludeChanged {
			return finish(domain.FileRestoreChanged, "工具寫入之後又被改過")
		}
		item.Reason = "工具寫入之後又被改過"
	}
	if !input.Apply {
		return finish(domain.FileRestoreReady, item.Reason)
	}
	// 目前的內容也先保存，這次還原才能取消；保存不了就不動它。
	saved, err := s.save(func() (*os.File, error) { return openRegular(root, name) })
	if err != nil || saved.Exists && saved.Hash == "" {
		return finish(domain.FileRestoreFailed, "無法保存目前的內容，因此沒有還原")
	}
	if saved.Hash != current {
		return finish(domain.FileRestoreChanged, "檔案正在被修改")
	}
	if err := s.append(fileRecord{Run: restoreID, Path: target.path, Before: &saved, After: target.before.Hash}); err != nil {
		return finish(domain.FileRestoreFailed, "無法記錄這次還原，因此沒有還原")
	}
	if target.before.Exists {
		err = s.publish(root, name, *target.before)
	} else if err = root.Remove(name); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return finish(domain.FileRestoreFailed, "寫回檔案失敗")
	}
	if !slices.Contains(s.restored, target.path) {
		s.restored = append(s.restored, target.path)
	}
	return finish(domain.FileRestoreDone, item.Reason)
}

// publish 把保存的內容寫回同一目錄的暫存檔，核對後才取代目標。
func (s *fileHistoryState) publish(root *os.Root, name string, saved savedFile) error {
	source, err := os.Open(s.blob(saved.Hash))
	if err != nil {
		return err
	}
	defer source.Close()
	if err := root.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+"-"+domain.NewID(restoreIDPrefix))
	target, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(target, sum), source)
	if err == nil && hex.EncodeToString(sum.Sum(nil)) != saved.Hash {
		err = errors.New("saved content was modified")
	}
	if err == nil {
		err = target.Chmod(saved.Mode.Perm())
	}
	if err == nil {
		err = target.Sync()
	}
	if err = errors.Join(err, target.Close()); err != nil {
		return err
	}
	return root.Rename(temporary, name)
}

// state 讀取或建立對話的狀態；create 為 false 且沒有任何紀錄時回傳 nil。
func (r *FileHistoryRepository) state(sessionID string, create bool) (*fileHistoryState, error) {
	sessionID = strings.TrimSpace(sessionID)
	if !safeStoreID(sessionID, "session_") {
		return nil, fmt.Errorf("%w: invalid session reference", domain.ErrInvalidInput)
	}
	if state := r.states[sessionID]; state != nil {
		return state, nil
	}
	root, volatile, err := resolveVolatileRoot(&r.roots, sessionID, r.sessionsRoot)
	if err != nil {
		return nil, err
	}
	state := &fileHistoryState{directory: filepath.Join(root, sessionID, FileHistoryDirectory), fileLimit: maxSavedFileBytes, maximum: maxSavedSessionBytes, seen: map[string]struct{}{}}
	if volatile {
		state.fileLimit, state.maximum = maxSavedFileBytesRAM, maxSavedSessionBytesRAM
	}
	entries, err := os.ReadDir(state.directory)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return nil, nil
		}
		// 不建立上層目錄：對話可能剛被刪除，不能因此留下只有檔案內容的目錄。
		err = os.Mkdir(state.directory, 0o700)
	}
	if err != nil {
		return nil, fmt.Errorf("open file history: %w", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), unfinishedContentPrefix) {
			_ = os.Remove(filepath.Join(state.directory, entry.Name())) // 上次中斷時留下的。
		} else if info, err := entry.Info(); err == nil && entry.Name() != fileHistoryRecords {
			state.stored += info.Size()
		}
	}
	err = state.records(func(record fileRecord) {
		switch {
		case record.Marker == restoredReported:
			state.restored = nil
			return
		case strings.HasPrefix(record.Run, restoreIDPrefix+"_") && !slices.Contains(state.restored, record.Path):
			state.restored = append(state.restored, record.Path)
		}
		if record.Run != state.run {
			state.run, state.seen = record.Run, map[string]struct{}{}
		}
		state.seen[record.Path] = struct{}{}
	})
	if err != nil {
		return nil, err
	}
	if len(r.states) >= maxCachedFileHistories {
		clear(r.states)
	}
	r.states[sessionID] = state
	return state, nil
}

func (s *fileHistoryState) blob(hash string) string { return filepath.Join(s.directory, hash) }

// holds 判斷內容是否仍在。雜湊值同時是檔名，先確認格式，紀錄被改過時也不會指向其他檔案。
func (s *fileHistoryState) holds(saved savedFile) bool {
	if decoded, err := hex.DecodeString(saved.Hash); err != nil || len(decoded) != sha256.Size {
		return false
	}
	info, err := os.Lstat(s.blob(saved.Hash))
	return err == nil && info.Mode().IsRegular() && info.Size() == saved.Size
}

// touch 標示內容仍會用到；makeRoom 從最久沒有用到的開始移除。
func (s *fileHistoryState) touch(saved savedFile) {
	if s.holds(saved) {
		now := time.Now()
		_ = os.Chtimes(s.blob(saved.Hash), now, now)
	}
}

// records 依序讀取紀錄。無法解析的行略過：中斷的寫入最多影響一筆，不應讓其他檔案無法還原。
func (s *fileHistoryState) records(visit func(fileRecord)) error {
	file, err := os.Open(filepath.Join(s.directory, fileHistoryRecords))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read file history: %w", err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, maxFileHistoryRecordBytes)
	for scanner.Scan() {
		var record fileRecord
		if json.Unmarshal(scanner.Bytes(), &record) == nil {
			visit(record)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read file history: %w", err)
	}
	return nil
}

// append 寫入一筆紀錄。開頭的換行讓前一筆即使只寫了一半，也不會連帶毀掉這一筆。
func (s *fileHistoryState) append(record fileRecord) error {
	record.At = time.Now().UTC()
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode file history: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(s.directory, fileHistoryRecords), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("write file history: %w", err)
	}
	_, err = file.Write(slices.Concat([]byte{'\n'}, line, []byte{'\n'}))
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write file history: %w", err)
	}
	return nil
}

// save 保存檔案目前的內容。檔案不存在或過大都不是錯誤，由回傳值說明。
func (s *fileHistoryState) save(open func() (*os.File, error)) (savedFile, error) {
	source, err := open()
	if errors.Is(err, fs.ErrNotExist) {
		return savedFile{}, nil
	}
	if err != nil {
		return savedFile{}, fmt.Errorf("save previous content: %w", err)
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return savedFile{}, fmt.Errorf("save previous content: %w", err)
	}
	if !info.Mode().IsRegular() {
		return savedFile{}, errors.New("save previous content: not a regular file")
	}
	saved := savedFile{Exists: true, Size: info.Size(), Mode: info.Mode().Perm()}
	if saved.Size > s.fileLimit {
		return saved, nil
	}
	temporary, err := os.CreateTemp(s.directory, unfinishedContentPrefix+"*")
	if err != nil {
		return savedFile{}, fmt.Errorf("save previous content: %w", err)
	}
	defer os.Remove(temporary.Name())
	sum := sha256.New()
	saved.Size, err = io.Copy(io.MultiWriter(temporary, sum), io.LimitReader(source, s.fileLimit+1))
	if err = errors.Join(err, temporary.Close()); err != nil {
		return savedFile{}, fmt.Errorf("save previous content: %w", err)
	}
	if saved.Size > s.fileLimit {
		return saved, nil
	}
	saved.Hash = hex.EncodeToString(sum.Sum(nil))
	if s.holds(saved) {
		s.touch(saved)
		return saved, nil
	}
	s.makeRoom(saved.Size)
	if err := replaceFile(temporary.Name(), s.blob(saved.Hash)); err != nil {
		return savedFile{}, fmt.Errorf("save previous content: %w", err)
	}
	s.stored += saved.Size
	return saved, nil
}

// makeRoom 在超過上限時移除最舊的內容；對應的檔案之後會回報無法還原。
func (s *fileHistoryState) makeRoom(size int64) {
	if s.stored+size <= s.maximum {
		return
	}
	entries, _ := os.ReadDir(s.directory)
	contents := make([]fs.FileInfo, 0, len(entries))
	s.stored = 0
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && !strings.HasPrefix(entry.Name(), ".") && entry.Name() != fileHistoryRecords {
			contents, s.stored = append(contents, info), s.stored+info.Size()
		}
	}
	slices.SortFunc(contents, func(left, right fs.FileInfo) int { return left.ModTime().Compare(right.ModTime()) })
	for _, info := range contents {
		// 多移除一些，之後的每次寫入才不必重新掃描目錄。
		if s.stored+size <= s.maximum*3/4 {
			return
		}
		if os.Remove(filepath.Join(s.directory, info.Name())) == nil {
			s.stored -= info.Size()
		}
	}
}

// openContainingRoot 找出包含 path 的工作目錄。紀錄的路徑已解析過連結，因此根目錄也以解析後的位置比對。
func openContainingRoot(roots []string, path string) (*os.Root, string, error) {
	for _, value := range roots {
		if value = strings.TrimSpace(value); value == "" {
			continue
		}
		candidates := []string{value}
		if resolved, err := filepath.EvalSymlinks(value); err == nil && resolved != value {
			candidates = append(candidates, resolved)
		}
		for _, candidate := range candidates {
			name, err := filepath.Rel(candidate, path)
			if err != nil || name == "." || !filepath.IsLocal(name) {
				continue
			}
			if root, err := os.OpenRoot(candidate); err == nil {
				return root, name, nil
			}
		}
	}
	return nil, "", domain.ErrNotFound
}

func openRegular(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return root.Open(name)
}

// hashFile 回傳檔案目前的 SHA-256；檔案不存在時為空字串。
func hashFile(root *os.Root, name string) (string, error) {
	file, err := openRegular(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
