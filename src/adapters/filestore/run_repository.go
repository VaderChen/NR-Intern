package filestore

import (
	"AgenticService/src/domain"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// defaultRunRetention 是 runs.json 保留的 run 筆數上限。
//
// 這個檔案每次 Save 都整份重寫，而一次 run 會 Save 好幾次（啟動、狀態轉換、完成）。
// 限制含本文的明細大小，避免大型工具結果不斷拖慢狀態寫入；精簡用量快照另行
// 保留至 Session 刪除，因此淘汰明細不會讓累計值倒退。
const defaultRunRetention = 500

type RunRepository struct {
	mu        sync.RWMutex
	filePath  string
	runs      map[string]domain.Run
	usage     map[string]runUsageSnapshot
	retention int
	protected map[string]bool
	// pruned 記下被淘汰的 run，讓呼叫端有機會清掉對應的事件檔。
	pruned []string
	// revision 是目前 runs.json 的識別碼，空字串代表還沒有這份檔案或由舊版本寫出；journaled 是異動檔目前的
	// 大小，負值代表內容不明。兩者都會讓下次改為重寫整份。見 run_journal.go。
	revision  string
	journaled int64
	// places 是已保存的 Run 在檔案中的位置，reasoning 是只在目前程序保留的思考內容。見 run_content.go。
	places    map[string]runPlace
	reasoning map[string]string
}

// 只保留統計所需欄位，不延長提示、工具參數或結果本文的保留期。
// 用 Run ID 覆寫快照，而不是增量相加，取消收尾或重複 Save 才不會重複計費。
type runUsageSnapshot struct {
	SessionID string          `json:"session_id"`
	Usage     domain.RunUsage `json:"usage"`
}

func NewRunRepository(dataDir string) (*RunRepository, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, fmt.Errorf("%w: data directory is required", domain.ErrInvalidInput)
	}
	root := filepath.Join(dataDir, "runs")
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("create run store: %w", err)
	}
	repository := &RunRepository{
		filePath:  filepath.Join(root, "runs.json"),
		runs:      map[string]domain.Run{},
		usage:     map[string]runUsageSnapshot{},
		retention: defaultRunRetention,
		protected: map[string]bool{},
		places:    map[string]runPlace{},
		reasoning: map[string]string{},
	}
	if err := repository.load(); err != nil {
		return nil, err
	}
	changed := repository.markInterruptedRuns() || repository.journaled < 0
	if len(repository.pruneLocked()) > 0 {
		changed = true
	}
	if changed {
		if err := repository.persistLocked(); err != nil {
			return nil, err
		}
	}
	return repository, nil
}

// TakePrunedRunIDs 取出並清空自上次呼叫以來被淘汰的 run ID。
//
// RunRepository 不知道事件檔放在哪裡，所以不自己刪；由同時握有兩個 store 的
// 呼叫端接手。回傳後就從清單移除，避免重複處理。
func (r *RunRepository) TakePrunedRunIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pruned) == 0 {
		return nil
	}
	values := r.pruned
	r.pruned = nil
	return values
}

// terminalRunStatus 判斷 run 是否已經結束、不會再被寫入。
func terminalRunStatus(status domain.RunStatus) bool {
	switch status {
	case domain.RunStatusCompleted, domain.RunStatusFailed, domain.RunStatusCanceled:
		return true
	default:
		return false
	}
}

// volatileRun 判斷這個 run 是否屬於記憶體隔離對話（因此不會寫進 runs.json）。
func volatileRun(run domain.Run) bool {
	return domain.EphemeralProjectCodeFromID(run.SessionID) != ""
}

// pruneLocked 把 run 數量壓回上限，最舊的先淘汰。回傳被淘汰的項目。
//
// 揮發與持久分兩組各自計算上限。混在一起算的話，根本不會落地的 run 會把該落地
// 的擠出 runs.json——使用者在隔離專案跑得越多，一般專案的歷史消失得越快，而且
// 完全看不出原因。分開之後兩邊互不影響，揮發那組也仍有上限，不會無限成長。
func (r *RunRepository) pruneLocked() []domain.Run {
	if r.retention <= 0 || len(r.runs) <= r.retention {
		return nil
	}
	return append(r.pruneGroupLocked(false), r.pruneGroupLocked(true)...)
}

func (r *RunRepository) pruneGroupLocked(volatile bool) (removed []domain.Run) {
	count, eligible := 0, 0
	for _, run := range r.runs {
		if volatileRun(run) != volatile {
			continue
		}
		count++
		if terminalRunStatus(run.Status) && !r.protected[run.ID] {
			eligible++
		}
	}
	if count <= r.retention || eligible == 0 {
		return nil
	}
	// 配額包含所有狀態，但排序只需要可淘汰紀錄的 ID 與建立時間。
	type candidate struct {
		ID        string
		CreatedAt time.Time
	}
	ordered := make([]candidate, 0, eligible)
	for _, run := range r.runs {
		if volatileRun(run) == volatile && terminalRunStatus(run.Status) && !r.protected[run.ID] {
			ordered = append(ordered, candidate{ID: run.ID, CreatedAt: run.CreatedAt})
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].CreatedAt.Before(ordered[j].CreatedAt)
	})
	excess := count - r.retention
	for _, run := range ordered {
		if excess <= 0 {
			break
		}
		if value, ok := r.runs[run.ID]; ok {
			removed = append(removed, value)
		}
		delete(r.runs, run.ID)
		r.pruned = append(r.pruned, run.ID)
		excess--
	}
	return removed
}

func (r *RunRepository) ProtectRun(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.protected == nil {
		r.protected = make(map[string]bool)
	}
	r.protected[id] = true
}

func (r *RunRepository) ReleaseRun(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.protected, id)
	r.coolLocked(id)
	// 留待下一次 Save 整理，釋放生命週期保護本身不觸發不可回報的磁碟寫入。
}

func (r *RunRepository) Save(ctx context.Context, run domain.Run) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	run.ID = strings.TrimSpace(run.ID)
	run.SessionID = strings.TrimSpace(run.SessionID)
	if run.ID == "" {
		return fmt.Errorf("%w: run id is required", domain.ErrInvalidInput)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if previous, ok := r.runs[run.ID]; ok && previous.SessionID != run.SessionID {
		return fmt.Errorf("%w: run session cannot change", domain.ErrConflict)
	}
	if previous, ok := r.usage[run.ID]; ok {
		if previous.SessionID != run.SessionID {
			return fmt.Errorf("%w: run usage session cannot change", domain.ErrConflict)
		}
		// 狀態更新省略 usage 時仍保留既有快照，避免 Run 與 Session 查詢互相矛盾。
		if run.Usage == nil {
			usage := cloneUsage(previous.Usage)
			run.Usage = &usage
		}
	}
	previousRun, hadRun := r.runs[run.ID]
	previousUsage, hadUsage := r.usage[run.ID]
	previousPlace, hadPlace := r.places[run.ID]
	r.runs[run.ID] = cloneRun(run)
	delete(r.places, run.ID) // 先前保存的內容不再適用。
	r.rememberUsage(run)
	prunedBefore := len(r.pruned)
	removed := r.pruneLocked()
	if err := r.commitLocked(run, removed); err != nil {
		// 磁碟失敗時回復受影響的項目，必須連淘汰清單一起回復。
		r.pruned = r.pruned[:prunedBefore]
		for _, value := range removed {
			r.runs[value.ID] = value
		}
		restoreEntry(r.runs, run.ID, previousRun, hadRun)
		restoreEntry(r.usage, run.ID, previousUsage, hadUsage)
		restoreEntry(r.places, run.ID, previousPlace, hadPlace)
		return err
	}
	for _, value := range removed {
		delete(r.places, value.ID)
		delete(r.reasoning, value.ID)
	}
	r.coolLocked(run.ID)
	return nil
}

func restoreEntry[T any](values map[string]T, id string, previous T, existed bool) {
	if existed {
		values[id] = previous
	} else {
		delete(values, id)
	}
}

func (r *RunRepository) Get(_ context.Context, id string) (domain.Run, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id = strings.TrimSpace(id)
	if _, ok := r.runs[id]; !ok {
		return domain.Run{}, fmt.Errorf("%w: run %q", domain.ErrNotFound, id)
	}
	files := r.files()
	defer files.close()
	return r.loadLocked(id, files)
}

func (r *RunRepository) List(_ context.Context, sessionID string) ([]domain.Run, error) {
	return r.list(sessionID, nil, true)
}

// ListByStatus 見 ports.RunStatusLister。
func (r *RunRepository) ListByStatus(_ context.Context, sessionID string, statuses []domain.RunStatus) ([]domain.Run, error) {
	return r.list(sessionID, statuses, true)
}

// ListStates 見 ports.RunStateLister。
func (r *RunRepository) ListStates(_ context.Context, sessionID string) ([]domain.Run, error) {
	return r.list(sessionID, nil, false)
}

func (r *RunRepository) list(sessionID string, statuses []domain.RunStatus, content bool) ([]domain.Run, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	files := r.files()
	defer files.close()
	items := []domain.Run{}
	for id, run := range r.runs {
		if sessionID != "" && run.SessionID != sessionID || len(statuses) > 0 && !slices.Contains(statuses, run.Status) {
			continue
		}
		if !content {
			run.Input, run.Result = "", nil
			run = cloneRun(run)
		} else {
			var err error
			if run, err = r.loadLocked(id, files); err != nil {
				return nil, err
			}
		}
		items = append(items, run)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	return items, nil
}

func (r *RunRepository) ListSessionRunUsage(ctx context.Context, sessionID string) ([]domain.RunUsage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	// 固定順序也避免浮點加總因 map 遍歷順序改變而跳動。
	ids := make([]string, 0)
	for id, value := range r.usage {
		if value.SessionID == sessionID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	values := make([]domain.RunUsage, 0, len(ids))
	for _, id := range ids {
		values = append(values, cloneUsage(r.usage[id].Usage))
	}
	return values, nil
}

// ListRunUsageBySession 見 ports.RunUsageBySessionReader。
func (r *RunRepository) ListRunUsageBySession(ctx context.Context) (map[string][]domain.RunUsage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.usage))
	for id := range r.usage {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	values := make(map[string][]domain.RunUsage)
	for _, id := range ids {
		value := r.usage[id]
		values[value.SessionID] = append(values[value.SessionID], cloneUsage(value.Usage))
	}
	return values, nil
}

func (r *RunRepository) FindByIdempotencyKey(_ context.Context, sessionID string, key string) (domain.Run, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for id, run := range r.runs {
		if run.SessionID == sessionID && run.IdempotencyKey == key {
			files := r.files()
			defer files.close()
			return r.loadLocked(id, files)
		}
	}
	return domain.Run{}, fmt.Errorf("%w: idempotency key", domain.ErrNotFound)
}

// DeleteSession 在記憶體隔離 Project 重啟清理時移除整個 Session 的 Run。
// 回傳 ID 讓呼叫端同步刪除分開保存的事件檔，避免只剩無法從介面抵達的稽核資料。
func (r *RunRepository) DeleteSession(ctx context.Context, sessionID string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("%w: session id is required", domain.ErrInvalidInput)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	deleted := []string{}
	previous, previousUsage := map[string]domain.Run{}, map[string]runUsageSnapshot{}
	for id, run := range r.runs {
		if run.SessionID == sessionID {
			previous[id] = run
			deleted = append(deleted, id)
			delete(r.runs, id)
		}
	}
	for id, value := range r.usage {
		if value.SessionID == sessionID {
			previousUsage[id] = value
			delete(r.usage, id)
		}
	}
	if len(deleted) > 0 || len(previousUsage) > 0 {
		if err := r.persistLocked(); err != nil {
			maps.Copy(r.runs, previous)
			maps.Copy(r.usage, previousUsage)
			return nil, err
		}
		for _, id := range deleted {
			delete(r.reasoning, id)
		}
	}
	// 已併回的異動檔也含提問與回覆本文，刪除對話時不可留下；先前沒有刪除成功的，這裡再試一次。
	if r.journaled == 0 {
		if err := r.removeJournalLocked(); err != nil {
			return nil, err
		}
	}
	if len(deleted) == 0 {
		return nil, nil
	}
	sort.Strings(deleted)
	return deleted, nil
}

func (r *RunRepository) load() error {
	file, err := os.Open(r.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read run store: %w", err)
	}
	defer file.Close()
	if r.revision, err = readRunFile(file, r.addStored, r.usage); err != nil {
		return fmt.Errorf("decode run store: %w", err)
	}
	// 舊格式只能遷移尚存的快照，已被舊版本淘汰的 token 不可臆測補回。
	for _, run := range r.runs {
		r.rememberUsage(run)
	}
	return r.replayJournal()
}

// addStored 加入一筆從檔案讀取的 Run。
func (r *RunRepository) addStored(id string, run domain.Run, place runPlace) {
	delete(r.places, id)
	if run.Result == nil || run.Result.Message.Reasoning == "" && run.Result.Message.Continuation == nil {
		r.places[id] = place
	} else {
		// 舊檔案可能含有思考內容與續接狀態；不記位置，下次就會重新編碼而不是原樣搬移。
		run, _ = persistedRun(run)
	}
	r.runs[id] = run
	r.coolLocked(id)
}

func (r *RunRepository) rememberUsage(run domain.Run) {
	if run.Usage != nil {
		r.usage[run.ID] = runUsageSnapshot{SessionID: run.SessionID, Usage: cloneUsage(*run.Usage)}
	}
}

// persistLocked 重寫整份 runs.json 並清除異動檔。
func (r *RunRepository) persistLocked() error {
	temporary, revision := r.filePath+".tmp", domain.NewID("rev")
	files := r.files()
	places, err := createRunFile(temporary, revision, r.runs, r.usage, func(id string) ([]byte, error) { return r.storedLocked(id, files) })
	files.close() // Windows 無法取代仍開啟的檔案。
	if err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("write run store: %w", err)
	}
	if err := replaceFile(temporary, r.filePath); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("replace run store: %w", err)
	}
	r.revision, r.journaled = revision, 0
	for id, place := range places {
		place.cold = r.places[id].cold
		places[id] = place
	}
	r.places = places
	for id := range places {
		r.coolLocked(id)
	}
	// 沒有刪除成功也不影響內容：識別碼已不相符，讀取時會忽略，下次寫入前清空。
	_ = r.removeJournalLocked()
	return nil
}

func (r *RunRepository) markInterruptedRuns() bool {
	changed := false
	for id, run := range r.runs {
		if run.Status != domain.RunStatusQueued && run.Status != domain.RunStatusRunning && run.Status != domain.RunStatusPaused && run.Status != domain.RunStatusWaitingApproval {
			continue
		}
		now := time.Now().UTC()
		run.Status = domain.RunStatusFailed
		run.Error = &domain.RunError{Code: "server_restarted", Message: "run interrupted by server restart", Retryable: true}
		run.CompletedAt = &now
		r.runs[id] = run
		changed = true
	}
	return changed
}

func cloneRun(run domain.Run) domain.Run {
	copyRun := run
	copyRun.AttachmentIDs = append([]string(nil), run.AttachmentIDs...)
	if run.StartedAt != nil {
		value := *run.StartedAt
		copyRun.StartedAt = &value
	}
	if run.CompletedAt != nil {
		value := *run.CompletedAt
		copyRun.CompletedAt = &value
	}
	if run.Metadata != nil {
		copyRun.Metadata = make(map[string]any, len(run.Metadata))
		for key, value := range run.Metadata {
			copyRun.Metadata[key] = value
		}
	}
	if run.Result != nil {
		result := *run.Result
		if run.Result.BudgetExceeded != nil {
			value := *run.Result.BudgetExceeded
			result.BudgetExceeded = &value
		}
		if run.Result.Completion != nil {
			value := *run.Result.Completion
			value.UnresolvedFailures = append([]domain.UnresolvedToolFailure(nil), value.UnresolvedFailures...)
			result.Completion = &value
		}
		if run.Result.Usage != nil {
			usage := cloneUsage(*run.Result.Usage)
			result.Usage = &usage
		}
		copyRun.Result = &result
	}
	if run.Usage != nil {
		usage := cloneUsage(*run.Usage)
		copyRun.Usage = &usage
	}
	if run.Error != nil {
		runError := *run.Error
		copyRun.Error = &runError
	}
	if run.PendingApproval != nil {
		approval := *run.PendingApproval
		if run.PendingApproval.Arguments != nil {
			approval.Arguments = make(map[string]any, len(run.PendingApproval.Arguments))
			for key, value := range run.PendingApproval.Arguments {
				approval.Arguments[key] = value
			}
		}
		copyRun.PendingApproval = &approval
	}
	return copyRun
}

func cloneUsage(value domain.RunUsage) domain.RunUsage {
	if len(value.ByModel) > 0 {
		parts := make([]domain.RunUsage, 0, len(value.ByModel))
		for _, part := range value.ByModel {
			part.ByModel = nil
			parts = append(parts, cloneUsage(part))
		}
		value.ByModel = parts
	}
	if value.EstimatedCostUSD != nil {
		cost := *value.EstimatedCostUSD
		value.EstimatedCostUSD = &cost
	}
	return value
}
