package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"AgenticService/src/ports"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	conversationStateVersion = 1
	// maxConversationState 是單一對話的大小上限；超過時不更新，重新啟動後該對話從頭建立快取。
	maxConversationState = 1 << 20
	// conversationSaveInterval 是 Run 進行中更新紀錄的最短間隔。長工作中途被強制結束時，最多只少掉這段時間的註記；
	// Run 結束時一定會更新。
	conversationSaveInterval = 30 * time.Second
	// localPromptLifetime 是本機推論伺服器沿用舊狀態的期限：它們保留最近的內容直到被其他請求取代，沒有固定的期限。
	localPromptLifetime = 24 * time.Hour
)

// conversationState 是重新啟動後仍要沿用的內容。少了它，註記會從歷史中消失、工具目錄會縮回精簡版，
// 下一個請求的開頭就與上次不同，整段歷史都要重新計算。
//
// 與對話存放在一起，每個 Run 結束時更新。只在關閉程式時保存並不夠：程式可能當機或被強制結束。
type conversationState struct {
	Version     int                  `json:"version"`
	SessionID   string               `json:"session_id"`
	UsedAt      time.Time            `json:"used_at"`
	Notes       []conversationNote   `json:"notes,omitempty"`
	Turn        int                  `json:"turn"`
	Run         int                  `json:"run"`
	Thinking    *string              `json:"thinking,omitempty"`
	Opening     *conversationOpening `json:"opening,omitempty"`
	Provider    string               `json:"provider,omitempty"`
	Model       string               `json:"model,omitempty"`
	CacheHit    bool                 `json:"cache_hit,omitempty"`
	Unusable    bool                 `json:"cache_unusable,omitempty"`
	OwnPlanning bool                 `json:"own_planning,omitempty"`
	OwnFinal    bool                 `json:"own_final,omitempty"`
	InputTokens int                  `json:"input_tokens,omitempty"`
	Listed      []string             `json:"listed_tools,omitempty"`
	Scope       string               `json:"scope,omitempty"`
	HasCatalog  bool                 `json:"has_catalog,omitempty"`
	Tools       []string             `json:"tools,omitempty"`
	LoadedTools []string             `json:"loaded_tools,omitempty"`
	Fallback    bool                 `json:"fallback,omitempty"`
}

type conversationNote struct {
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	Anchor    string `json:"anchor,omitempty"`
	Event     bool   `json:"event,omitempty"`
	Turn      int    `json:"turn,omitempty"`
	Run       int    `json:"run,omitempty"`
	Withdrawn bool   `json:"withdrawn,omitempty"`
	Thinking  string `json:"thinking,omitempty"`
	// Tools 見 harnessNote.tools。
	Tools []*domain.ToolDefinition `json:"tools,omitempty"`
}

type conversationOpening struct {
	Message domain.Message `json:"message"`
	Before  string         `json:"before"`
}

// encodeConversation 略過還沒送出的註記：它們不在上一次請求裡。
func encodeConversation(sessionID string, value runConversation, catalog *toolCatalogState, now time.Time) ([]byte, error) {
	state := conversationState{
		Version: conversationStateVersion, SessionID: sessionID, UsedAt: now, Turn: value.notes.turn, Run: value.notes.run,
		Provider: value.cache.provider, Model: value.cache.model, CacheHit: value.cache.hit, Unusable: value.cache.unusable, OwnPlanning: value.cache.ownPlanning, OwnFinal: value.cache.ownFinal,
		InputTokens: value.inputTokens, Thinking: value.notes.thinking, Listed: value.listed, Scope: value.scope,
	}
	for _, note := range value.notes.entries {
		if !note.pending {
			state.Notes = append(state.Notes, conversationNote{note.kind, note.text, note.anchor, note.event, note.turn, note.run, note.withdrawn, note.thinking, note.tools})
		}
	}
	if value.opening.before != "" {
		state.Opening = &conversationOpening{Message: value.opening.message, Before: value.opening.before}
	}
	if catalog != nil {
		state.HasCatalog, state.Tools, state.LoadedTools, state.Fallback = true, catalog.names, catalog.loaded, catalog.fallback
	}
	return json.Marshal(state)
}

func decodeConversation(data []byte) (conversationState, error) {
	var state conversationState
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("decode conversation state: %w", err)
	}
	if state.Version != conversationStateVersion {
		return state, fmt.Errorf("unsupported conversation state version %d", state.Version)
	}
	return state, nil
}

func (s conversationState) conversation() runConversation {
	value := runConversation{
		notes:       &runNotes{turn: s.Turn, run: s.Run, thinking: s.Thinking},
		cache:       promptCacheEvidence{provider: s.Provider, model: s.Model, hit: s.CacheHit, unusable: s.Unusable, ownPlanning: s.OwnPlanning, ownFinal: s.OwnFinal},
		inputTokens: s.InputTokens,
		listed:      s.Listed,
		scope:       s.Scope,
	}
	for _, note := range s.Notes {
		value.notes.entries = append(value.notes.entries, harnessNote{
			kind: note.Kind, text: note.Text, anchor: note.Anchor, event: note.Event, turn: note.Turn, run: note.Run, withdrawn: note.Withdrawn, thinking: note.Thinking, tools: note.Tools,
		})
	}
	value.notes.sent = value.notes.entries
	if s.Opening != nil {
		value.opening = openingRequest{message: s.Opening.Message, before: s.Opening.Before}
	}
	return value
}

// saveConversation 更新對話的提示狀態。失敗只影響之後的快取，不影響工作；隔離專案的內容不能寫到磁碟。
func (r *Runner) saveConversation(ctx context.Context, sessionID string, value runConversation, catalog *toolCatalogState) {
	store, ok := r.Sessions.(ports.PromptStateStore)
	if !ok || value.volatile || value.notes == nil {
		return
	}
	data, err := encodeConversation(sessionID, value, catalog, time.Now())
	if err == nil && len(data) > maxConversationState {
		return
	}
	if err == nil {
		err = store.WritePromptState(context.WithoutCancel(ctx), sessionID, data)
	}
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		logging.Or(r.Logger).Warn("conversation state not saved", "session_id", sessionID, "error", err)
	}
}

// recallConversation 在記憶體沒有這個對話的狀態時，改用上次保存的內容。
func (r *Runner) recallConversation(ctx context.Context, sessionID string) {
	store, ok := r.Sessions.(ports.PromptStateStore)
	if !ok {
		return
	}
	now := time.Now()
	if _, known := r.conversations.load(sessionID, now); known {
		return
	}
	data, err := store.ReadPromptState(ctx, sessionID)
	if errors.Is(err, domain.ErrNotFound) {
		return
	}
	var state conversationState
	if err == nil {
		state, err = decodeConversation(data)
	}
	if err != nil {
		logging.Or(r.Logger).Warn("conversation state ignored", "session_id", sessionID, "error", err)
		return
	}
	if state.SessionID != sessionID || state.UsedAt.After(now) || now.Sub(state.UsedAt) > r.promptLifetime(state.Provider, state.Model) {
		return
	}
	r.conversations.store(sessionID, state.conversation(), now)
	if state.HasCatalog {
		r.catalogs.store(sessionID, toolCatalogState{names: state.Tools, loaded: state.LoadedTools, fallback: state.Fallback}, now)
	}
}

// promptLifetime 是上游可能仍保留這段提示的時間。
func (r *Runner) promptLifetime(provider, model string) time.Duration {
	if r.localPrefix(provider, model) {
		return localPromptLifetime
	}
	return sessionMemoryLifetime
}
