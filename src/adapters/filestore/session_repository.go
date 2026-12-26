package filestore

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/valueutil"
	"AgenticService/src/ports"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sessionMetadataFile = "session.json"
	sessionEntriesFile  = "entries.jsonl"
)

// ProjectRoots 決定資料要落在哪個根目錄。
//
// 記憶體隔離專案的資料要放在該專案自己的 RAM disk 上，而不是 dataDir。
// 歸屬資訊編碼在 ID 裡（對話建立後不會換專案，見
// Service.validateEphemeralSessionMove），所以 RootFor 只需要字串解析，
// 不必查詢狀態，也沒有需要失效的快取。
//
// Session、計畫、附件用 Session ID 解析，事件檔用 Run ID——Run ID 沿用所屬
// Session 的編碼，因此同一個實作能服務兩種 ID，不需要各自的解析器。
//
// 需要兩個方法而不是單一函式：讀寫單一項目靠 ID 解析就夠，但 List 要
// 列舉所有對話，必須知道還有哪些根目錄存在，否則側邊欄會看不到隔離專案的對話。
type ProjectRoots interface {
	// RootFor 回傳指定 ID 應該使用的根目錄；空字串代表使用預設根。
	RootFor(id string) string
	// AdditionalRoots 回傳預設根以外、也可能存放資料的根目錄。
	// 已經消失的根（例如 RAM disk 尚未掛載）可以直接省略。
	AdditionalRoots() []string
}

// SessionIDFactory 產生新的 Session ID。
//
// 記憶體隔離專案要把歸屬編進 ID，而判斷「這個 Project 是不是隔離的」需要查
// Project 儲存——那是 filestore 不該知道的事，所以做成注入點。
// 成功且回傳空字串代表使用預設格式；失敗不得降級到一般磁碟儲存。
type SessionIDFactory func(context.Context, string) (string, error)

type SessionRepository struct {
	root string
	// roots 用 atomic 讀取：它在啟動時設定一次、之後只讀，而 sessionDir
	// 是每次存取都會經過的熱路徑，不值得為它加鎖。
	roots     atomic.Pointer[ProjectRoots]
	idFactory atomic.Pointer[SessionIDFactory]

	mu    sync.Mutex
	locks [64]sync.Mutex
	// indexes 是各 session transcript 的位置索引，見 session_index.go。
	indexes indexCache[*entryIndex]
	// metadata 是各 session.json 最近一次解碼的結果，見 session_metadata.go。
	metadata sessionMetadata
	// syncFile 只供測試觀察落盤時機；nil 使用 (*os.File).Sync。
	syncFile func(*os.File) error
	// writeFile 只供測試模擬寫到一半的失敗；nil 使用 (*os.File).Write。
	writeFile func(*os.File, []byte) (int, error)
}

// SetProjectRoots 注入根目錄解析。傳入 nil 會回到單一根目錄的行為。
func (r *SessionRepository) SetProjectRoots(roots ProjectRoots) {
	if r == nil {
		return
	}
	if roots == nil {
		r.roots.Store(nil)
		return
	}
	r.roots.Store(&roots)
}

// SetSessionIDFactory 注入 Session ID 產生方式。傳入 nil 會回到預設格式。
func (r *SessionRepository) SetSessionIDFactory(factory SessionIDFactory) {
	if r == nil {
		return
	}
	if factory == nil {
		r.idFactory.Store(nil)
		return
	}
	r.idFactory.Store(&factory)
}

// newSessionID 產生新的 Session ID。
func (r *SessionRepository) newSessionID(ctx context.Context, projectID string) (string, error) {
	if factory := r.idFactory.Load(); factory != nil {
		id, err := (*factory)(ctx, projectID)
		if err != nil {
			return "", err
		}
		if id = strings.TrimSpace(id); id != "" {
			return id, nil
		}
	}
	return domain.NewID("session"), nil
}

// resolveVolatileRoot 解析 ID 應該使用的根目錄，供本套件各儲存共用。
//
// routed 為 true 代表落在額外的根（RAM disk），呼叫端可據此再往下開子目錄。
//
// ID 宣告自己屬於記憶體隔離專案、卻找不到對應的根目錄時回傳錯誤，而不是退回
// fallback。退回等於把該對話寫上硬碟——那正是這個功能保證不會發生的事，而且
// 不會有任何錯誤訊息，使用者要到重啟後才會發現資料還在。磁碟不在，就當那份
// 資料不存在。
func resolveVolatileRoot(roots *atomic.Pointer[ProjectRoots], id, fallback string) (root string, routed bool, err error) {
	loaded := roots.Load()
	if loaded != nil {
		if resolved := strings.TrimSpace((*loaded).RootFor(id)); resolved != "" {
			return resolved, true, nil
		}
	}
	if domain.EphemeralProjectCodeFromID(id) != "" {
		return "", false, fmt.Errorf("%w: %q 所屬記憶體隔離專案的 RAM disk 未掛載", domain.ErrNotFound, id)
	}
	return fallback, false, nil
}

// searchRoots 回傳列舉 session 時要掃描的所有根目錄，預設根排在最前面。
func (r *SessionRepository) searchRoots() []string {
	result := []string{r.root}
	roots := r.roots.Load()
	if roots == nil {
		return result
	}
	seen := map[string]bool{r.root: true}
	for _, root := range (*roots).AdditionalRoots() {
		if root = strings.TrimSpace(root); root != "" && !seen[root] {
			seen[root] = true
			result = append(result, root)
		}
	}
	return result
}

func NewSessionRepository(dataDir string) (*SessionRepository, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, fmt.Errorf("%w: data directory is required", domain.ErrInvalidInput)
	}
	root := filepath.Join(dataDir, "sessions")
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("create session store: %w", err)
	}
	return &SessionRepository{root: root}, nil
}

func (r *SessionRepository) Create(ctx context.Context, agentID string, input domain.CreateSessionInput) (domain.Session, error) {
	return r.create(ctx, agentID, input, nil)
}

// create 建立對話。fill 可以在對話出現在清單之前放入內容；失敗時移除整個目錄。
func (r *SessionRepository) create(ctx context.Context, agentID string, input domain.CreateSessionInput, fill func(directory string, session *domain.Session) error) (domain.Session, error) {
	if err := ctx.Err(); err != nil {
		return domain.Session{}, err
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return domain.Session{}, fmt.Errorf("%w: agent id is required", domain.ErrInvalidInput)
	}
	thinkingMode, err := domain.NormalizeThinkingMode(input.ThinkingMode)
	if err != nil {
		return domain.Session{}, err
	}
	input.ThinkingMode = thinkingMode
	position := 0
	existing, err := r.List(ctx, agentID)
	if err != nil {
		return domain.Session{}, err
	}
	workspaceID := strings.TrimSpace(input.WorkspaceID)
	projectID := strings.TrimSpace(input.ProjectID)
	for _, value := range existing {
		if value.WorkspaceID == workspaceID && value.ProjectID == projectID && value.Position >= position {
			position = value.Position + 1
		}
	}
	localNow := time.Now()
	now := localNow.UTC()
	// ID 決定目錄落在哪個根，所以要在建立目錄之前產生。
	sessionID, err := r.newSessionID(ctx, projectID)
	if err != nil {
		return domain.Session{}, fmt.Errorf("resolve session storage: %w", err)
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	workspace := filepath.Join(directory, "workspace")
	if err := os.MkdirAll(workspace, 0o750); err != nil {
		return domain.Session{}, fmt.Errorf("create session workspace: %w", err)
	}
	metadata := valueutil.CloneMap(input.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	delete(metadata, "sandbox_roots")
	metadata["workspace_root"] = workspace
	permissionProfile := strings.TrimSpace(input.PermissionProfile)
	if permissionProfile == "" {
		permissionProfile = "default"
	}
	session := domain.Session{
		ID:                sessionID,
		AgentID:           agentID,
		WorkspaceID:       workspaceID,
		ProjectID:         projectID,
		Title:             valueutil.FirstNonEmpty(input.Title, localNow.Format("01/02 15:04")),
		ProviderID:        strings.TrimSpace(input.ProviderID),
		Model:             strings.TrimSpace(input.Model),
		ThinkingMode:      input.ThinkingMode,
		LockPlans:         input.LockPlans,
		PermissionProfile: permissionProfile,
		Pinned:            input.Pinned,
		Position:          position,
		Metadata:          metadata,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if session.Pinned {
		session.PinnedAt = &now
	}
	if fill != nil {
		if err := fill(directory, &session); err != nil {
			return domain.Session{}, errors.Join(err, os.RemoveAll(directory))
		}
		if err := r.writeSessionLocked(session); err != nil {
			return domain.Session{}, errors.Join(err, os.RemoveAll(directory))
		}
		return session, nil
	}
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	if err := r.writeSessionLocked(session); err != nil {
		return domain.Session{}, err
	}
	entriesPath := filepath.Join(directory, sessionEntriesFile)
	file, err := os.OpenFile(entriesPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return domain.Session{}, fmt.Errorf("create session transcript: %w", err)
	}
	if err := file.Close(); err != nil {
		return domain.Session{}, fmt.Errorf("close session transcript: %w", err)
	}
	return session, nil
}

func (r *SessionRepository) List(ctx context.Context, agentID string) ([]domain.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessions := []domain.Session{}
	seen := map[string]bool{}
	for index, root := range r.searchRoots() {
		items, err := os.ReadDir(root)
		if err != nil {
			// 預設根讀不到是真的故障；額外的根可能只是 RAM disk 還沒掛載，
			// 那不該讓整份清單失敗。
			if index == 0 {
				return nil, fmt.Errorf("list sessions: %w", err)
			}
			continue
		}
		for _, item := range items {
			if !item.IsDir() || seen[item.Name()] {
				continue
			}
			session, readErr := r.Get(ctx, item.Name())
			if readErr != nil {
				continue
			}
			if strings.TrimSpace(agentID) != "" && session.AgentID != strings.TrimSpace(agentID) {
				continue
			}
			seen[item.Name()] = true
			sessions = append(sessions, session)
		}
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt) })
	return sessions, nil
}

func (r *SessionRepository) Get(ctx context.Context, sessionID string) (domain.Session, error) {
	if err := ctx.Err(); err != nil {
		return domain.Session{}, err
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	session, err := r.metadata.read(filepath.Join(directory, sessionMetadataFile))
	if errors.Is(err, os.ErrNotExist) {
		return domain.Session{}, fmt.Errorf("%w: session %q", domain.ErrNotFound, sessionID)
	}
	if err != nil {
		return domain.Session{}, err
	}
	// transcript 的 append 不重寫 session.json，因此最後活動時間取兩者較晚者。
	if info, statErr := os.Stat(filepath.Join(directory, sessionEntriesFile)); statErr == nil {
		if modified := info.ModTime().UTC(); modified.After(session.UpdatedAt) {
			session.UpdatedAt = modified
		}
	}
	return session, nil
}

// requireSession 只確認 Session 存在。讀寫 transcript 不需要中繼資料，每一步都解碼一次沒有用途。
func (r *SessionRepository) requireSession(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(directory, sessionMetadataFile)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: session %q", domain.ErrNotFound, sessionID)
		}
		return fmt.Errorf("read session: %w", err)
	}
	return nil
}

func (r *SessionRepository) Update(ctx context.Context, session domain.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(session.ID) == "" {
		return fmt.Errorf("%w: session id is required", domain.ErrInvalidInput)
	}
	lock := r.sessionLock(session.ID)
	lock.Lock()
	defer lock.Unlock()
	if _, err := r.Get(ctx, session.ID); err != nil {
		return err
	}
	session.UpdatedAt = time.Now().UTC()
	return r.writeSessionLocked(session)
}

func (r *SessionRepository) Delete(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return err
	}
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	if _, err := os.Stat(filepath.Join(directory, sessionMetadataFile)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: session %q", domain.ErrNotFound, sessionID)
		}
		return err
	}
	if err := os.RemoveAll(directory); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	r.metadata.forget(filepath.Join(directory, sessionMetadataFile))
	r.mu.Lock()
	r.indexes.delete(sessionID)
	r.mu.Unlock()
	return nil
}

func (r *SessionRepository) AppendEntry(ctx context.Context, sessionID string, entry domain.SessionEntry) (domain.SessionEntry, error) {
	saved, err := r.AppendEntries(ctx, sessionID, []domain.SessionEntry{entry})
	if err != nil {
		return domain.SessionEntry{}, err
	}
	return saved[0], nil
}

// AppendEntries 依序附加多筆 entry，只寫入一次並等待一次落盤；返回時全部已落盤。
// 無法編碼時回報 ErrInvalidInput，且檔案沒有任何變動。
func (r *SessionRepository) AppendEntries(ctx context.Context, sessionID string, entries []domain.SessionEntry) ([]domain.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	if err := r.requireSession(ctx, sessionID); err != nil {
		return nil, err
	}
	entriesPath := filepath.Join(directory, sessionEntriesFile)
	sequence, err := r.nextSequenceLocked(ctx, sessionID, entriesPath)
	if err != nil {
		return nil, err
	}
	saved := make([]domain.SessionEntry, len(entries))
	records := make([]indexedEntry, len(entries))
	buffer := lineBuffers.Get().(*bytes.Buffer)
	buffer.Reset()
	defer keepLineBuffer(buffer)
	encoder := json.NewEncoder(buffer)
	for i, entry := range entries {
		if strings.TrimSpace(entry.ID) == "" {
			entry.ID = domain.NewID("entry")
		}
		entry.SessionID = sessionID
		entry.Sequence = sequence + int64(i)
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = time.Now().UTC()
		}
		if entry.Message != nil {
			entry.Message.SessionID = sessionID
			if entry.Message.CreatedAt.IsZero() {
				entry.Message.CreatedAt = entry.CreatedAt
			}
		}
		entry = withoutPersistedReasoning(entry)
		offset := buffer.Len()
		// 內容與 json.Marshal 相同，並附上換行。
		if err := encoder.Encode(entry); err != nil {
			return nil, fmt.Errorf("%w: encode session entry: %w", domain.ErrInvalidInput, err)
		}
		saved[i] = entry
		records[i] = indexedEntry{sequence: entry.Sequence, entryType: entry.Type, offset: int64(offset),
			user: entry.Type == domain.SessionEntryMessage && entry.Message != nil && entry.Message.Role == "user"}
	}
	payload := buffer.Bytes()
	file, err := os.OpenFile(entriesPath, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o640)
	if err != nil {
		return nil, fmt.Errorf("open session transcript: %w", err)
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat opened session transcript: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	separator := 0
	if before.Size() > 0 {
		var tail [1]byte
		if _, err := file.ReadAt(tail[:], before.Size()-1); err != nil {
			return nil, fmt.Errorf("read session transcript boundary: %w", err)
		}
		if tail[0] != '\n' {
			// 合法 JSON 尾筆可以沒有換行，但新 entry 仍必須從下一行開始。
			payload = append([]byte{'\n'}, payload...)
			separator = 1
		}
	}
	for i := range records {
		records[i].offset += before.Size() + int64(separator)
	}
	// 任何寫入／Sync 失敗都可能留下尾筆；後續取號必須重掃，不能重用舊序號。
	indexed := false
	defer func() {
		if !indexed {
			r.mu.Lock()
			r.indexes.delete(sessionID)
			r.mu.Unlock()
		}
	}()
	if written, err := r.write(file, payload); err != nil {
		if written > 0 {
			err = errors.Join(err, r.undoPartialAppend(file, before.Size(), int64(written)))
		}
		return nil, fmt.Errorf("append session transcript: %w", err)
	}
	if err := r.sync(file); err != nil {
		return nil, fmt.Errorf("sync session transcript: %w", err)
	}
	after, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat appended session transcript: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close session transcript: %w", err)
	}
	// 索引就地延長，不必為了下一次讀取重掃整個檔案。
	r.noteAppendedEntries(sessionID, records, before, after, len(payload))
	indexed = true
	// 這裡刻意不重寫 session.json。一次 run 會 append 十幾筆 entry，
	// 每筆都做一次完整 marshal + 暫存檔 + rename 只為了更新 UpdatedAt，
	// 是長 session 變慢的主因之一。UpdatedAt 改由讀取時併入 transcript 的 mtime。
	return saved, nil
}

// undoPartialAppend 移除自己剛寫入的半筆內容，例如磁碟寫滿。留著它會讓整個對話從此無法讀寫，釋出空間也不會恢復。
// 寫入前的長度是在同一個檔案上確認的，因此只移除這次的內容；長度對不上代表有其他寫入，保留原檔。
// 來源不明的不完整尾筆不在此處理，仍拒絕追加並保留原檔。
func (r *SessionRepository) undoPartialAppend(file *os.File, size, written int64) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() != size+written {
		return fmt.Errorf("session transcript changed while appending")
	}
	if err := file.Truncate(size); err != nil {
		return err
	}
	return r.sync(file)
}

func (r *SessionRepository) write(file *os.File, data []byte) (int, error) {
	if r.writeFile != nil {
		return r.writeFile(file, data)
	}
	return file.Write(data)
}

func (r *SessionRepository) sync(file *os.File) error {
	if r.syncFile != nil {
		return r.syncFile(file)
	}
	return file.Sync()
}

// entryHeader 讓掃描 transcript 時能先判斷是否需要完整解碼。
// 大型工具輸出佔了 transcript 絕大部分體積，跳過它們是主要的節省來源。
type entryHeader struct {
	Sequence int64
	Type     string
}

// decodeEntryHeader 只讀到取得 sequence 與 type 為止就停止解析。
//
// 用 json.Unmarshal 解成小結構仍然會掃過整行（包含幾十 KB 的工具輸出），
// 因此這裡改用 streaming decoder：SessionEntry 的欄位順序讓這兩個欄位出現在
// message 與 data 之前，實務上只會讀到行首一小段。欄位順序不同也仍然正確，
// 只是要多跳過幾個值。
func decodeEntryHeader(line []byte) (entryHeader, error) {
	decoder := json.NewDecoder(bytes.NewReader(line))
	token, err := decoder.Token()
	if err != nil {
		return entryHeader{}, err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return entryHeader{}, fmt.Errorf("session entry is not a JSON object")
	}
	header := entryHeader{}
	haveSequence := false
	haveType := false
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return entryHeader{}, err
		}
		key, _ := keyToken.(string)
		switch key {
		case "sequence":
			if err := decoder.Decode(&header.Sequence); err != nil {
				return entryHeader{}, err
			}
			haveSequence = true
		case "type":
			if err := decoder.Decode(&header.Type); err != nil {
				return entryHeader{}, err
			}
			haveType = true
		default:
			var skipped json.RawMessage
			if err := decoder.Decode(&skipped); err != nil {
				return entryHeader{}, err
			}
		}
		if haveSequence && haveType {
			return header, nil
		}
	}
	return header, nil
}

// scanEntries 逐行掃描 transcript，只對 accept 回傳 true 的行做完整解碼。
func (r *SessionRepository) scanEntries(ctx context.Context, sessionID string, accept func(entryHeader) bool, visit func(domain.SessionEntry) error) error {
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return err
	}
	if err := r.requireSession(ctx, sessionID); err != nil {
		return err
	}
	file, err := os.Open(filepath.Join(directory, sessionEntriesFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open session transcript: %w", err)
	}
	defer file.Close()
	if err := readJSONLines(ctx, file, func(line []byte) error {
		if len(line) == 0 {
			return nil
		}
		header, err := decodeEntryHeader(line)
		if err != nil {
			return fmt.Errorf("decode session entry header: %w", err)
		}
		if accept != nil && !accept(header) {
			return nil
		}
		var entry domain.SessionEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("decode session entry: %w", err)
		}
		entry = withoutPersistedReasoning(entry)
		if err := visit(entry); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return fmt.Errorf("scan session transcript: %w", err)
	}
	return nil
}

// ListEntriesAfter 只讀取序號大於 afterSequence 的部分，而且只解碼 domain.SessionEntry.ForHistory 保留的內容。
//
// 用索引直接 seek 到起點，不從檔頭掃起：壓縮後每個 turn 需要的通常只是最後幾筆，
// 但檔案本身不會因為壓縮而變小，從頭掃的成本會隨 session 長度無上限成長。
func (r *SessionRepository) ListEntriesAfter(ctx context.Context, sessionID string, afterSequence int64) ([]domain.SessionEntry, error) {
	entries, _, _, err := r.entriesPage(ctx, sessionID, afterSequence, 0, historyView)
	return entries, err
}

// ListEntriesPage 從 afterSequence 之後最多讀取 limit 筆，並回報後面是否還有。
//
// limit <= 0 表示不限筆數。剩餘筆數由索引直接得出，不需要為了 has_more 多讀一次檔案。
func (r *SessionRepository) ListEntriesPage(ctx context.Context, sessionID string, afterSequence int64, limit int) ([]domain.SessionEntry, bool, error) {
	entries, _, hasMore, err := r.entriesPage(ctx, sessionID, afterSequence, limit, fullView)
	return entries, hasMore, err
}

// ListConversationPage 與 ListEntriesPage 讀取相同範圍，但只解碼畫面需要的內容。
// 工具結果佔了 transcript 絕大部分體積，略過的紀錄只讀到行首的型別為止。
func (r *SessionRepository) ListConversationPage(ctx context.Context, sessionID string, afterSequence int64, limit int) ([]domain.SessionEntry, int64, bool, error) {
	return r.entriesPage(ctx, sessionID, afterSequence, limit, conversationView)
}

// entryView 決定讀取紀錄時解碼哪些內容。
type entryView int

const (
	fullView entryView = iota
	conversationView
	historyView
)

// entriesPage 另外回傳讀到的最後序號：只取畫面內容時，略過的紀錄仍要推進分頁位置。
func (r *SessionRepository) entriesPage(ctx context.Context, sessionID string, afterSequence int64, limit int, view entryView) ([]domain.SessionEntry, int64, bool, error) {
	last := afterSequence
	if err := ctx.Err(); err != nil {
		return nil, last, false, err
	}
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return nil, last, false, err
	}
	if err := r.requireSession(ctx, sessionID); err != nil {
		return nil, last, false, err
	}
	path := filepath.Join(directory, sessionEntriesFile)
	index, indexErr := r.entryIndexFor(ctx, sessionID, path)
	if indexErr != nil {
		// 索引建不起來（序號不遞增、檔案損毀）時退回全檔掃描，功能不受影響。
		entries := []domain.SessionEntry{}
		scanErr := r.scanEntries(ctx, sessionID,
			func(header entryHeader) bool { return header.Sequence > afterSequence },
			func(entry domain.SessionEntry) error {
				entries = append(entries, entry)
				return nil
			})
		if scanErr != nil {
			return nil, last, false, scanErr
		}
		hasMore := limit > 0 && len(entries) > limit
		if hasMore {
			entries = entries[:limit]
		}
		if len(entries) > 0 {
			last = entries[len(entries)-1].Sequence
		}
		switch view {
		case conversationView:
			entries = domain.ConversationEntries(entries)
		case historyView:
			for index, entry := range entries {
				entries[index] = entry.ForHistory()
			}
		}
		return entries, last, hasMore, nil
	}
	r.mu.Lock()
	offset, remaining := index.offsetAfter(afterSequence)
	var headers []entryHeader
	if view == historyView {
		headers = index.headersAfter(afterSequence)
	}
	r.mu.Unlock()
	if remaining == 0 {
		return []domain.SessionEntry{}, last, false, nil
	}
	wanted := remaining
	hasMore := false
	if limit > 0 && limit < remaining {
		wanted = limit
		hasMore = true
	}
	if view == conversationView {
		entries := []domain.SessionEntry{}
		err := r.readEntryLinesAt(ctx, path, offset, wanted, func(line []byte) error {
			entry, sequence, keep, err := decodeConversationEntry(line)
			if err != nil {
				return err
			}
			last = sequence
			if keep {
				entries = append(entries, entry)
			}
			return nil
		})
		if err != nil {
			return nil, last, false, err
		}
		return entries, last, hasMore, nil
	}
	entries := make([]domain.SessionEntry, 0, wanted)
	decode := decodeEntry
	if view == historyView {
		// 序號與型別取自索引：過半的紀錄與歷史無關，連行首都不必解析。
		omitted := ports.OmittedContent(ctx)
		decode = func(line []byte) (domain.SessionEntry, error) {
			return decodeHistoryEntry(line, headers[len(entries)], omitted)
		}
	}
	if err := r.readEntryLinesAt(ctx, path, offset, wanted, func(line []byte) error {
		entry, err := decode(line)
		if err != nil {
			return err
		}
		entries = append(entries, entry)
		return nil
	}); err != nil {
		return nil, last, false, err
	}
	if len(entries) > 0 {
		last = entries[len(entries)-1].Sequence
	}
	return entries, last, hasMore, nil
}

func decodeEntry(line []byte) (domain.SessionEntry, error) {
	var entry domain.SessionEntry
	if err := json.Unmarshal(line, &entry); err != nil {
		return domain.SessionEntry{}, fmt.Errorf("decode session entry: %w", err)
	}
	return withoutPersistedReasoning(entry), nil
}

// historyEntry 以外層的同名欄位取代內嵌的欄位，讓附帶資料裡用不到的內容直接略過而不配置。
type historyEntry struct {
	domain.SessionEntry
	Message *historyMessage `json:"message"`
}

type historyMessage struct {
	domain.Message
	Metadata domain.HistoryMetadata `json:"metadata"`
}

// shortHistoryEntry 另外略過訊息正文：已移出提示的工具結果可能有數 MB，不必為了換成一行說明而解碼。
type shortHistoryEntry struct {
	domain.SessionEntry
	Message *struct {
		historyMessage
		Content skippedValue `json:"content"`
	} `json:"message"`
}

type skippedValue struct{}

func (*skippedValue) UnmarshalJSON([]byte) error { return nil }

// decodeHistoryEntry 的結果與完整解碼後取 ForHistory 相同，但不含 omitted 所列訊息的正文。
func decodeHistoryEntry(line []byte, header entryHeader, omitted map[int64]struct{}) (domain.SessionEntry, error) {
	if !domain.HistoryEntryType(header.Type) {
		return domain.SessionEntry{Sequence: header.Sequence, Type: header.Type}, nil
	}
	var value historyEntry
	if _, found := omitted[header.Sequence]; found {
		var short shortHistoryEntry
		if err := json.Unmarshal(line, &short); err != nil {
			return domain.SessionEntry{}, fmt.Errorf("decode session entry: %w", err)
		}
		value.SessionEntry = short.SessionEntry
		if short.Message != nil {
			value.Message = &short.Message.historyMessage
		}
	} else if err := json.Unmarshal(line, &value); err != nil {
		return domain.SessionEntry{}, fmt.Errorf("decode session entry: %w", err)
	}
	entry := value.SessionEntry
	if value.Message != nil {
		message := value.Message.Message
		message.Metadata = value.Message.Metadata.Map()
		entry.Message = &message
	}
	return withoutPersistedReasoning(entry), nil
}

// decodeConversationEntry 解碼一筆畫面需要的紀錄；不需要的只回傳序號。
func decodeConversationEntry(line []byte) (domain.SessionEntry, int64, bool, error) {
	header, err := decodeEntryHeader(line)
	if err != nil {
		return domain.SessionEntry{}, 0, false, fmt.Errorf("decode session entry header: %w", err)
	}
	if !domain.ConversationEntryType(header.Type) {
		return domain.SessionEntry{}, header.Sequence, false, nil
	}
	if header.Type == domain.SessionEntryMessage {
		// 先只看角色與產出檔案，不為了丟棄工具結果而配置它的全文。
		var probe struct {
			Message struct {
				Role     string `json:"role"`
				IsError  bool   `json:"is_error"`
				Metadata struct {
					ProducedPaths json.RawMessage `json:"produced_paths"`
				} `json:"metadata"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &probe) == nil && probe.Message.Role == "tool" && (probe.Message.IsError || len(probe.Message.Metadata.ProducedPaths) == 0) {
			return domain.SessionEntry{}, header.Sequence, false, nil
		}
	}
	var entry domain.SessionEntry
	if err := json.Unmarshal(line, &entry); err != nil {
		return domain.SessionEntry{}, 0, false, fmt.Errorf("decode session entry: %w", err)
	}
	entry, keep := withoutPersistedReasoning(entry).ForConversation()
	return entry, header.Sequence, keep, nil
}

// readEntriesAt 從指定位移解碼最多 count 筆 entry。
func (r *SessionRepository) readEntriesAt(ctx context.Context, path string, offset int64, count int, visit func(domain.SessionEntry)) error {
	return r.readEntryLinesAt(ctx, path, offset, count, func(line []byte) error {
		entry, err := decodeEntry(line)
		if err != nil {
			return err
		}
		visit(entry)
		return nil
	})
}

// readEntryLinesAt 從指定位移逐行讀取最多 count 筆；line 只在 visit 期間有效。
func (r *SessionRepository) readEntryLinesAt(ctx context.Context, path string, offset int64, count int, visit func(line []byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open session transcript: %w", err)
	}
	defer file.Close()
	read := 0
	err = readJSONLinesAt(ctx, file, offset, func(_ int64, line []byte) error {
		if read >= count {
			return errStopReading
		}
		if err := visit(line); err != nil {
			return err
		}
		read++
		if read >= count {
			return errStopReading
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopReading) {
		return fmt.Errorf("read session transcript: %w", err)
	}
	return nil
}

// errStopReading 讓 readJSONLinesAt 在取滿筆數後立刻停止，不再讀剩下的檔案。
var errStopReading = errors.New("stop reading session transcript")

// LatestEntryOfType 回傳指定型別中序號最大的 entry。
//
// 型別存在索引裡，因此不必掃描檔案就能算出位置，只讀那一行。
func (r *SessionRepository) LatestEntryOfType(ctx context.Context, sessionID, entryType string) (domain.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return domain.SessionEntry{}, err
	}
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	entryType = strings.TrimSpace(entryType)
	directory, dirErr := r.sessionDir(sessionID)
	if dirErr != nil {
		return domain.SessionEntry{}, dirErr
	}
	if err := r.requireSession(ctx, sessionID); err != nil {
		return domain.SessionEntry{}, err
	}
	path := filepath.Join(directory, sessionEntriesFile)
	if index, indexErr := r.entryIndexFor(ctx, sessionID, path); indexErr == nil {
		r.mu.Lock()
		offset, ok := index.latestOffsetOfType(entryType)
		r.mu.Unlock()
		if !ok {
			return domain.SessionEntry{}, fmt.Errorf("%w: %s entry in session %q", domain.ErrNotFound, entryType, sessionID)
		}
		var latest domain.SessionEntry
		found := false
		if err := r.readEntriesAt(ctx, path, offset, 1, func(entry domain.SessionEntry) {
			latest = entry
			found = true
		}); err != nil {
			return domain.SessionEntry{}, err
		}
		if !found {
			return domain.SessionEntry{}, fmt.Errorf("%w: %s entry in session %q", domain.ErrNotFound, entryType, sessionID)
		}
		return latest, nil
	}
	found := false
	var latest domain.SessionEntry
	err := r.scanEntries(ctx, sessionID,
		func(header entryHeader) bool { return header.Type == entryType },
		func(entry domain.SessionEntry) error {
			if !found || entry.Sequence >= latest.Sequence {
				latest = entry
				found = true
			}
			return nil
		})
	if err != nil {
		return domain.SessionEntry{}, err
	}
	if !found {
		return domain.SessionEntry{}, fmt.Errorf("%w: %s entry in session %q", domain.ErrNotFound, entryType, sessionID)
	}
	return latest, nil
}

func (r *SessionRepository) ListEntries(ctx context.Context, sessionID string) ([]domain.SessionEntry, error) {
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	return r.listEntriesLocked(ctx, sessionID)
}

func (r *SessionRepository) listEntriesLocked(ctx context.Context, sessionID string) ([]domain.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	if err := r.requireSession(ctx, sessionID); err != nil {
		return nil, err
	}
	file, err := os.Open(filepath.Join(directory, sessionEntriesFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []domain.SessionEntry{}, nil
		}
		return nil, fmt.Errorf("open session transcript: %w", err)
	}
	defer file.Close()
	entries := []domain.SessionEntry{}
	if err := readJSONLines(ctx, file, func(line []byte) error {
		if len(line) == 0 {
			return nil
		}
		var entry domain.SessionEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("decode session entry: %w", err)
		}
		entry = withoutPersistedReasoning(entry)
		entries = append(entries, entry)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("scan session transcript: %w", err)
	}
	return entries, nil
}

// withoutPersistedReasoning 將思考內容限制在目前 Run 的記憶體生命週期內。
// 寫入端負責避免新增資料落盤，讀取端則兼容清除功能上線前已存在的 transcript，
// 確保歷史 API、Context 組裝與匯出都不會再次暴露舊的 reasoning。
func withoutPersistedReasoning(entry domain.SessionEntry) domain.SessionEntry {
	if entry.Message == nil || !strings.EqualFold(entry.Message.Role, "assistant") {
		return entry
	}
	message := *entry.Message
	message.Reasoning = ""
	entry.Message = &message
	return entry
}

// ListRecentMessages 只取尾端最多 limit 則訊息。
//
// 「最近幾則使用者說了什麼」是很常見的需求（例如工具檢索的查詢字串），但
// ListMessages 為此要把整份 transcript 解碼一遍：實測 3.6 MB 的對話要 13–18 ms、
// 解出 467 則訊息，而呼叫端只用到最後三則，且每個 Run 都付一次。
//
// 撤回記錄讓這件事不能只是「從尾端讀」：範圍內的撤回若指向範圍外的訊息，
// 截斷結果會與完整掃描不同。遇到這種情況就退回 ListMessages，
// 寧可慢一次也不要回傳與稽核紀錄不一致的內容。
func (r *SessionRepository) ListRecentMessages(ctx context.Context, sessionID string, limit int) ([]domain.Message, error) {
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	return r.recentMessagesLocked(ctx, sessionID, limit)
}

// VisitUserMessages 由新到舊走訪仍屬於對話的使用者訊息，visit 回傳 false 時停止。
//
// 工具檢索每個 Run 都需要最近幾則使用者訊息；長任務的一次要求之間可能隔著上百則工具輸出，
// 位置索引直接指出是哪幾行，不必為此解碼它們。遇到撤回紀錄時改由完整範圍判斷。
func (r *SessionRepository) VisitUserMessages(ctx context.Context, sessionID string, visit func(domain.Message) bool) error {
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return err
	}
	if err := r.requireSession(ctx, sessionID); err != nil {
		return err
	}
	path := filepath.Join(directory, sessionEntriesFile)
	visited := 0
	index, err := r.entryIndexFor(ctx, sessionID, path)
	if err == nil && len(index.records) == 0 {
		return nil
	}
	var file *os.File
	if err == nil {
		file, err = os.Open(path)
	}
	if err == nil {
		defer file.Close()
		retracted, known := index.kind(domain.SessionEntryMessagesRetracted)
		position := len(index.records) - 1
		for ; position >= 0; position-- {
			if err := ctx.Err(); err != nil {
				return err
			}
			record := index.records[position]
			if known && record.kind == retracted {
				break
			}
			if !record.user {
				continue
			}
			end := index.size
			if position+1 < len(index.records) {
				end = index.records[position+1].offset
			}
			line := make([]byte, end-record.offset)
			if _, err := file.ReadAt(line, record.offset); err != nil && !errors.Is(err, io.EOF) {
				return fmt.Errorf("read session transcript: %w", err)
			}
			var entry domain.SessionEntry
			if err := json.Unmarshal(line, &entry); err != nil {
				return fmt.Errorf("decode session entry: %w", err)
			}
			if entry.Message == nil || entry.Message.Role != "user" {
				continue
			}
			visited++
			if !visit(*withoutPersistedReasoning(entry).Message) {
				return nil
			}
		}
		if position < 0 {
			return nil
		}
	}
	messages, err := r.listMessagesLocked(ctx, sessionID)
	if err != nil {
		return err
	}
	for _, message := range slices.Backward(messages) {
		if message.Role != "user" {
			continue
		}
		if visited > 0 {
			visited--
			continue
		}
		if !visit(message) {
			return nil
		}
	}
	return nil
}

func (r *SessionRepository) recentMessagesLocked(ctx context.Context, sessionID string, limit int) ([]domain.Message, error) {
	if limit <= 0 {
		return r.listMessagesLocked(ctx, sessionID)
	}
	directory, err := r.sessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	if err := r.requireSession(ctx, sessionID); err != nil {
		return nil, err
	}
	path := filepath.Join(directory, sessionEntriesFile)
	index, indexErr := r.entryIndexFor(ctx, sessionID, path)
	if indexErr != nil {
		return r.listMessagesLocked(ctx, sessionID)
	}
	r.mu.Lock()
	offset, complete := index.offsetOfRecentType(domain.SessionEntryMessage, limit)
	r.mu.Unlock()
	if complete {
		return r.listMessagesLocked(ctx, sessionID)
	}
	messages := []domain.Message{}
	truncated := false
	if err := r.readEntriesFrom(ctx, path, offset, func(entry domain.SessionEntry) {
		if from := domain.RetractedFromMessageID(entry); from != "" {
			index := indexOfMessageID(messages, from)
			if index < 0 {
				// 撤回指向這個範圍之外的訊息，這裡算不出正確的截斷點。
				truncated = true
				return
			}
			messages = messages[:index]
			return
		}
		if entry.Type != domain.SessionEntryMessage || entry.Message == nil {
			return
		}
		messages = append(messages, *entry.Message)
	}); err != nil {
		return nil, err
	}
	if truncated {
		return r.listMessagesLocked(ctx, sessionID)
	}
	return messages, nil
}

// readEntriesFrom 從指定位移解碼到檔案結尾。
func (r *SessionRepository) readEntriesFrom(ctx context.Context, path string, offset int64, visit func(domain.SessionEntry)) error {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open session transcript: %w", err)
	}
	defer file.Close()
	if err := readJSONLinesAt(ctx, file, offset, func(_ int64, line []byte) error {
		var entry domain.SessionEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("decode session entry: %w", err)
		}
		visit(withoutPersistedReasoning(entry))
		return nil
	}); err != nil {
		return fmt.Errorf("read session transcript: %w", err)
	}
	return nil
}

func (r *SessionRepository) ListMessages(ctx context.Context, sessionID string) ([]domain.Message, error) {
	lock := r.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	return r.listMessagesLocked(ctx, sessionID)
}

func (r *SessionRepository) listMessagesLocked(ctx context.Context, sessionID string) ([]domain.Message, error) {
	messages := []domain.Message{}
	// 工具執行紀錄與訊息裡的工具結果是同一份內容，只取訊息時不必解碼第二份。
	err := r.scanEntries(ctx, sessionID, func(header entryHeader) bool {
		return header.Type == domain.SessionEntryMessage || header.Type == domain.SessionEntryMessagesRetracted
	}, func(entry domain.SessionEntry) error {
		// 撤回記錄把訊息串截到指定訊息之前：重新提問時，上一次的問題、回答與
		// 工具過程都不再屬於這個對話，但原始 entry 仍留在 transcript 供稽核。
		if from := domain.RetractedFromMessageID(entry); from != "" {
			if index := indexOfMessageID(messages, from); index >= 0 {
				messages = messages[:index]
			}
			return nil
		}
		if entry.Message != nil {
			messages = append(messages, *entry.Message)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return messages, nil
}

func indexOfMessageID(messages []domain.Message, messageID string) int {
	for index, message := range messages {
		if message.ID == messageID {
			return index
		}
	}
	return -1
}

func (r *SessionRepository) sessionDir(sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || sessionID == "." || sessionID == ".." || filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\\`) {
		return "", fmt.Errorf("%w: invalid session id", domain.ErrInvalidInput)
	}
	root, _, err := resolveVolatileRoot(&r.roots, sessionID, r.root)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, sessionID), nil
}

// PurgeVolatileResidue 刪除預設根底下宣稱屬於記憶體隔離專案的 session 目錄。
//
// 正確路由的隔離對話只存在於 RAM disk 上，所以 dataDir 出現這種目錄一定是殘留：
// 舊版本在磁碟未掛載時會靜靜退回 dataDir。這些目錄現在靠 List 找不到（根目錄
// 解析會直接失敗），所以另外掃一次，否則它們會永遠留在硬碟上。
func (r *SessionRepository) PurgeVolatileResidue() (int, error) {
	entries, err := os.ReadDir(r.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("scan session store: %w", err)
	}
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() || domain.EphemeralProjectCodeFromID(entry.Name()) == "" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(r.root, entry.Name())); err != nil {
			return removed, fmt.Errorf("delete memory-isolated session residue: %w", err)
		}
		r.mu.Lock()
		r.indexes.delete(entry.Name())
		r.mu.Unlock()
		removed++
	}
	return removed, nil
}

func (r *SessionRepository) sessionLock(sessionID string) *sync.Mutex {
	// 固定分片不因歷史對話累積而增加；刪除對話也不會讓既有等待者使用另一把鎖。
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(strings.TrimSpace(sessionID)))
	return &r.locks[hash.Sum32()%uint32(len(r.locks))]
}

func (r *SessionRepository) nextSequenceLocked(ctx context.Context, sessionID string, entriesPath string) (int64, error) {
	// 每次取號先驗證索引的檔案身分，避免還原／替換後沿用獨立的舊序號快取。
	//
	// 原本是把每一行完整 unmarshal 一次來找最大序號：那是整份 transcript 最貴的
	// 一種讀法（21 MB 約 74 ms），而需要的只是最後一筆的序號。
	if index, indexErr := r.entryIndexFor(ctx, sessionID, entriesPath); indexErr == nil {
		r.mu.Lock()
		last := index.lastSequence()
		r.mu.Unlock()
		return last + 1, nil
	} else if !errors.Is(indexErr, errUnsortedTranscript) {
		return 0, indexErr
	}
	file, err := os.Open(entriesPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 1, nil
		}
		return 0, err
	}
	defer file.Close()
	last := int64(0)
	if err := readJSONLines(ctx, file, func(line []byte) error {
		if len(bytes.TrimSpace(line)) == 0 {
			return nil
		}
		var entry domain.SessionEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("decode session entry: %w", err)
		}
		if entry.Sequence > last {
			last = entry.Sequence
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return last + 1, nil
}

// readJSONLines 不使用 bufio.Scanner 的固定 token 上限。Tool arguments 在 Provider
// 解碼後重新 JSON 編碼，跳脫字元可能讓單筆 entry 比原始模型事件大數倍；固定 8 MiB
// 上限會讓一筆合法 entry 毒化整個 append-only transcript。
// 傳給 visit 的內容只在呼叫期間有效，需要保留時必須自行複製。
func readJSONLines(ctx context.Context, reader io.Reader, visit func([]byte) error) error {
	buffered := borrowLineReader(reader)
	defer returnLineReader(buffered)
	var long []byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readTranscriptLine(buffered, &long)
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			if visitErr := visit(line); visitErr != nil {
				return visitErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// readTranscriptLine 讀取一行，不為每一行配置新的記憶體。
// 回傳內容只在下一次讀取前有效；超過緩衝區的長行會放在 long，並沿用同一塊記憶體。
func readTranscriptLine(reader *bufio.Reader, long *[]byte) ([]byte, error) {
	line, err := reader.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		return line, err
	}
	*long = append((*long)[:0], line...)
	for errors.Is(err, bufio.ErrBufferFull) {
		line, err = reader.ReadSlice('\n')
		*long = append(*long, line...)
	}
	return *long, err
}

func (r *SessionRepository) writeSessionLocked(session domain.Session) error {
	directory, err := r.sessionDir(session.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return fmt.Errorf("create session directory: %w", err)
	}
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return fmt.Errorf("encode session: %w", err)
	}
	target := filepath.Join(directory, sessionMetadataFile)
	temporary := target + ".tmp"
	if err := os.WriteFile(temporary, data, 0o640); err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	if err := replaceFile(temporary, target); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("replace session: %w", err)
	}
	r.metadata.forget(target)
	return nil
}
