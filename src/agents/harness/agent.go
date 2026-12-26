// Package harnessagent 把具體 Harness Runner 包裝成 application 可註冊的 AgentEngine。
// 它位於 use-case 層之外，避免 application 反向依賴具體推理引擎。
package harnessagent

import (
	"AgenticService/src/domain"
	harnesscore "AgenticService/src/harness"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

var _ ports.AgentEngine = (*Agent)(nil)

type Agent struct {
	descriptorMu sync.RWMutex
	descriptor   domain.AgentDescriptor
	sessions     ports.SessionRepository
	runner       *harnesscore.Runner
}

func New(descriptor domain.AgentDescriptor, sessions ports.SessionRepository, runner *harnesscore.Runner) (*Agent, error) {
	if strings.TrimSpace(descriptor.ID) == "" || sessions == nil || runner == nil {
		return nil, fmt.Errorf("%w: descriptor, session repository and runner are required", domain.ErrInvalidInput)
	}
	return &Agent{descriptor: descriptor, sessions: sessions, runner: runner}, nil
}

func (a *Agent) Descriptor() domain.AgentDescriptor {
	a.descriptorMu.RLock()
	defer a.descriptorMu.RUnlock()
	return a.descriptor
}

func (a *Agent) SetName(name string) {
	a.descriptorMu.Lock()
	a.descriptor.Name = strings.TrimSpace(name)
	a.descriptorMu.Unlock()
}

// SetRunBudget 讓管理設定只影響之後開始的工作；Runner 會在每次 Run 啟動時取得快照。
func (a *Agent) SetRunBudget(budget domain.RunBudget) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetBudget(budget)
}

// SetToolCallMode 供管理介面即時切換工具呼叫協定。
func (a *Agent) SetToolCallMode(mode harnesscore.ToolCallMode) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetToolCallMode(mode)
}

// SetToolRetrieval 供管理介面即時切換 MCP 工具目錄的檢索過濾。
func (a *Agent) SetToolRetrieval(enabled bool) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetToolRetrieval(enabled)
}

// SetProjectDocuments 供管理介面即時切換是否提供專案說明檔。
func (a *Agent) SetProjectDocuments(enabled bool) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetProjectDocuments(enabled)
}

// SetSubtasks 供管理介面即時切換是否提供子任務。
func (a *Agent) SetSubtasks(enabled bool) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetSubtasks(enabled)
}

// SetImageInput 供管理介面即時切換是否把圖片送給模型。
func (a *Agent) SetImageInput(enabled bool) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetImageInput(enabled)
}

// SetPDFInput 供管理介面即時切換是否把 PDF 直接送給模型。
func (a *Agent) SetPDFInput(enabled bool) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetPDFInput(enabled)
}

func (a *Agent) CreateSession(ctx context.Context, input domain.CreateSessionInput) (domain.Session, error) {
	thinkingMode, err := domain.NormalizeThinkingMode(input.ThinkingMode)
	if err != nil {
		return domain.Session{}, err
	}
	input.ThinkingMode = thinkingMode
	return a.sessions.Create(ctx, a.descriptor.ID, input)
}

var _ ports.SessionForkEngine = (*Agent)(nil)

// ForkSession 從指定訊息所在的工作結束處建立新的對話，沿用來源目前的模型與設定。
//
// 不沿用的部分：永久核准必須由新對話自己的核准流程開啟；排程的目錄範圍只屬於排程執行的對話。
func (a *Agent) ForkSession(ctx context.Context, sessionID string, input domain.ForkSessionInput) (domain.Session, error) {
	source, err := a.GetSession(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	forker, ok := a.sessions.(ports.SessionForker)
	if !ok {
		return domain.Session{}, fmt.Errorf("%w: the session store cannot fork sessions", domain.ErrInvalidInput)
	}
	messageID := strings.TrimSpace(input.MessageID)
	if messageID != "" {
		messages, err := a.sessions.ListMessages(ctx, sessionID)
		if err != nil {
			return domain.Session{}, err
		}
		// 已撤回的訊息仍在紀錄中，但不再屬於對話。
		if !slices.ContainsFunc(messages, func(message domain.Message) bool { return message.ID == messageID }) {
			return domain.Session{}, fmt.Errorf("%w: message %q is not part of this session", domain.ErrNotFound, messageID)
		}
	}
	metadata := maps.Clone(source.Metadata)
	for _, key := range []string{"workspace_root", "sandbox_roots", "schedule_id", "schedule_name"} {
		delete(metadata, key)
	}
	session, err := forker.Fork(ctx, source.ID, messageID, domain.CreateSessionInput{
		Title: strings.TrimSpace(input.Title), WorkspaceID: source.WorkspaceID, ProjectID: source.ProjectID, ProviderID: source.ProviderID, Model: source.Model,
		ThinkingMode: source.ThinkingMode, LockPlans: source.LockPlans, PermissionProfile: source.PermissionProfile, Metadata: metadata,
	})
	if err != nil {
		return domain.Session{}, err
	}
	a.runner.ForkConversation(ctx, source.ID, session)
	return session, nil
}

func (a *Agent) ListSessions(ctx context.Context) ([]domain.Session, error) {
	return a.sessions.List(ctx, a.descriptor.ID)
}

func (a *Agent) GetSession(ctx context.Context, sessionID string) (domain.Session, error) {
	session, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	if session.AgentID != a.descriptor.ID {
		return domain.Session{}, fmt.Errorf("%w: session %q", domain.ErrNotFound, sessionID)
	}
	return session, nil
}

func (a *Agent) DeleteSession(ctx context.Context, sessionID string) error {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return a.sessions.Delete(ctx, sessionID)
}

func (a *Agent) UpdateSession(ctx context.Context, sessionID string, input domain.UpdateSessionInput) (domain.Session, error) {
	if input.Title == nil && input.WorkspaceID == nil && input.ProjectID == nil && input.ProviderID == nil && input.Model == nil && input.ThinkingMode == nil && input.LockPlans == nil && input.PermissionProfile == nil && input.MemoryScope == nil && input.Pinned == nil && input.Position == nil {
		return domain.Session{}, fmt.Errorf("%w: at least one session field is required", domain.ErrInvalidInput)
	}
	session, err := a.GetSession(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	if input.Title != nil {
		session.Title = strings.TrimSpace(*input.Title)
		if session.Title == "" {
			return domain.Session{}, fmt.Errorf("%w: title cannot be empty", domain.ErrInvalidInput)
		}
	}
	if input.ProjectID != nil {
		session.ProjectID = strings.TrimSpace(*input.ProjectID)
	}
	if input.WorkspaceID != nil {
		session.WorkspaceID = strings.TrimSpace(*input.WorkspaceID)
	}
	if input.ProviderID != nil {
		session.ProviderID = strings.TrimSpace(*input.ProviderID)
	}
	if input.Model != nil {
		session.Model = strings.TrimSpace(*input.Model)
	}
	if input.ThinkingMode != nil {
		thinkingMode, normalizeErr := domain.NormalizeThinkingMode(*input.ThinkingMode)
		if normalizeErr != nil {
			return domain.Session{}, normalizeErr
		}
		session.ThinkingMode = thinkingMode
	}
	if input.LockPlans != nil {
		session.LockPlans = *input.LockPlans
	}
	if input.PermissionProfile != nil {
		session.PermissionProfile = strings.ToLower(strings.TrimSpace(*input.PermissionProfile))
		if session.PermissionProfile == "" {
			session.PermissionProfile = domain.DefaultPermissionProfile
		}
	}
	if input.MemoryScope != nil {
		if session.Metadata == nil {
			session.Metadata = map[string]any{}
		}
		if scope := strings.TrimSpace(*input.MemoryScope); scope != "" {
			session.Metadata["memory_scope"] = scope
		} else {
			delete(session.Metadata, "memory_scope")
		}
	}
	if input.Pinned != nil {
		session.Pinned = *input.Pinned
		if session.Pinned {
			if session.PinnedAt == nil {
				now := time.Now().UTC()
				session.PinnedAt = &now
			}
		} else {
			session.PinnedAt = nil
		}
	}
	if input.Position != nil {
		if *input.Position < 0 {
			return domain.Session{}, fmt.Errorf("%w: session position cannot be negative", domain.ErrInvalidInput)
		}
		session.Position = *input.Position
	}
	if err := a.sessions.Update(ctx, session); err != nil {
		return domain.Session{}, err
	}
	return a.GetSession(ctx, sessionID)
}

// SetPermanentToolApproval 是 Application 審核流程專用入口，不暴露在一般
// Session PATCH，避免 HTTP Client 未經一次人工核准就自行關閉後續審核。
func (a *Agent) SetPermanentToolApproval(ctx context.Context, sessionID string, enabled bool) (domain.Session, error) {
	session, err := a.GetSession(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	session.PermanentToolApproval = enabled
	if err := a.sessions.Update(ctx, session); err != nil {
		return domain.Session{}, err
	}
	return a.GetSession(ctx, sessionID)
}

func (a *Agent) ListMessages(ctx context.Context, sessionID string) ([]domain.Message, error) {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	return a.sessions.ListMessages(ctx, sessionID)
}

// RetractMessages 把 messageID 起的訊息移出對話，並回傳剩下的訊息。
//
// 只允許最後一則使用者訊息：重問中途的問題會讓後面所有回答失去依據，那不是
// 「重來一次」而是改寫歷史。transcript 不會被刪除，只是追加一筆撤回記錄。
func (a *Agent) RetractMessages(ctx context.Context, sessionID, messageID string) ([]domain.Message, error) {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return nil, fmt.Errorf("%w: message id is required", domain.ErrInvalidInput)
	}
	messages, err := a.sessions.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	lastUserIndex := -1
	target := -1
	for index, message := range messages {
		if strings.EqualFold(message.Role, "user") {
			lastUserIndex = index
		}
		if message.ID == messageID {
			target = index
		}
	}
	if target < 0 {
		return nil, fmt.Errorf("%w: message %q is not part of this session", domain.ErrNotFound, messageID)
	}
	if target != lastUserIndex {
		return nil, fmt.Errorf("%w: only the last user message can be retracted", domain.ErrInvalidInput)
	}
	if _, err := a.sessions.AppendEntry(ctx, sessionID, domain.SessionEntry{
		SessionID: sessionID,
		Type:      domain.SessionEntryMessagesRetracted,
		Data:      map[string]any{"from_message_id": messageID, "reason": "reask"},
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return nil, err
	}
	return a.sessions.ListMessages(ctx, sessionID)
}

func (a *Agent) ListEntries(ctx context.Context, sessionID string) ([]domain.SessionEntry, error) {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	return a.sessions.ListEntries(ctx, sessionID)
}

var _ ports.TranscriptVisitor = (*Agent)(nil)

// VisitMessages 逐筆走訪仍屬於對話的訊息，不必把整段對話留在記憶體。
func (a *Agent) VisitMessages(ctx context.Context, sessionID, containing string, visit func(domain.Message) error) error {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return ports.VisitMessages(ctx, a.sessions, sessionID, containing, visit)
}

// VisitEntries 逐筆走訪完整紀錄。
func (a *Agent) VisitEntries(ctx context.Context, sessionID string, visit func(domain.SessionEntry) error) error {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return ports.VisitEntries(ctx, a.sessions, sessionID, visit)
}

// ListEntriesPage 讓分頁在儲存層生效，而不是全部載入後再切一頁。
func (a *Agent) ListEntriesPage(ctx context.Context, sessionID string, afterSequence int64, limit int) ([]domain.SessionEntry, bool, error) {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return nil, false, err
	}
	return a.sessions.ListEntriesPage(ctx, sessionID, afterSequence, limit)
}

func (a *Agent) ListConversationPage(ctx context.Context, sessionID string, afterSequence int64, limit int) ([]domain.SessionEntry, int64, bool, error) {
	if _, err := a.GetSession(ctx, sessionID); err != nil {
		return nil, afterSequence, false, err
	}
	if reader, ok := a.sessions.(ports.ConversationEntryReader); ok {
		return reader.ListConversationPage(ctx, sessionID, afterSequence, limit)
	}
	entries, hasMore, err := a.sessions.ListEntriesPage(ctx, sessionID, afterSequence, limit)
	if err != nil {
		return nil, afterSequence, false, err
	}
	if len(entries) > 0 {
		afterSequence = entries[len(entries)-1].Sequence
	}
	return domain.ConversationEntries(entries), afterSequence, hasMore, nil
}

func (a *Agent) Run(ctx context.Context, input domain.RunInput, emit ports.AgentEventSink) (domain.RunResult, error) {
	session, err := a.GetSession(ctx, input.SessionID)
	if err != nil {
		return domain.RunResult{}, err
	}
	if providerID := strings.TrimSpace(input.ProviderID); providerID != "" {
		session.ProviderID = providerID
	}
	if model := strings.TrimSpace(input.Model); model != "" {
		session.Model = model
	}
	if sandboxRoots := stringSliceFromMap(input.Metadata, "sandbox_roots"); len(sandboxRoots) > 0 {
		if session.Metadata == nil {
			session.Metadata = map[string]any{}
		} else {
			cloned := make(map[string]any, len(session.Metadata)+1)
			for key, value := range session.Metadata {
				cloned[key] = value
			}
			session.Metadata = cloned
		}
		session.Metadata["sandbox_roots"] = sandboxRoots
	}
	thinkingMode := strings.TrimSpace(input.ThinkingMode)
	if thinkingMode == "" {
		if value, exists := input.Metadata["thinking_mode"]; exists {
			legacy, ok := value.(string)
			if !ok && value != nil {
				return domain.RunResult{}, fmt.Errorf("%w: thinking_mode must be a string", domain.ErrInvalidInput)
			}
			thinkingMode = legacy
		} else {
			thinkingMode = session.ThinkingMode
		}
	}
	thinkingMode, err = domain.NormalizeThinkingMode(thinkingMode)
	if err != nil {
		return domain.RunResult{}, err
	}
	return a.runner.Run(ctx, harnesscore.Input{
		RunID:          input.RunID,
		Session:        session,
		UserInput:      input.UserInput,
		ProviderID:     input.ProviderID,
		Model:          input.Model,
		ThinkingMode:   thinkingMode,
		Metadata:       input.Metadata,
		Inputs:         input.Inputs,
		ModelSelection: input.ModelSelection,
	}, harnesscore.EventSink(emit))
}

func stringSliceFromMap(values map[string]any, key string) []string {
	if values == nil {
		return nil
	}
	result := []string{}
	switch items := values[key].(type) {
	case []string:
		for _, item := range items {
			if item = strings.TrimSpace(item); item != "" {
				result = append(result, item)
			}
		}
	case []any:
		for _, value := range items {
			if item, ok := value.(string); ok {
				if item = strings.TrimSpace(item); item != "" {
					result = append(result, item)
				}
			}
		}
	}
	return result
}

// CompactSession 讓使用者在送出下一個問題之前先把 context 空間清出來。
func (a *Agent) CompactSession(ctx context.Context, sessionID string) (domain.ContextCompactionResult, error) {
	session, err := a.GetSession(ctx, sessionID)
	if err != nil {
		return domain.ContextCompactionResult{}, err
	}
	return a.runner.CompactSession(ctx, session)
}
