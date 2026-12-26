package harness

import (
	"AgenticService/src/domain"
	"AgenticService/src/internal/logging"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// ForkConversation 讓對話分支沿用來源的提示狀態。少了它，註記會從歷史中消失，分支的第一個請求就無法
// 重用來源已經建立的快取。失敗只影響快取，不影響分支本身。
func (r *Runner) ForkConversation(ctx context.Context, sourceID string, session domain.Session) {
	r.recallConversation(ctx, sourceID)
	now := time.Now()
	value, known := r.conversations.load(sourceID, now)
	if !known || value.notes == nil {
		return
	}
	messages, err := r.Sessions.ListMessages(ctx, session.ID)
	if err != nil {
		logging.Or(r.Logger).Warn("conversation state not copied", "session_id", session.ID, "error", err)
		return
	}
	// 依附於分支之後內容的註記不屬於這個對話；留下它們會被當成歷史已壓縮而重新排列。
	notes := *value.notes
	positions, _ := notePositions(messages, notes.entries)
	var dropped []harnessNote
	notes.entries = slices.DeleteFunc(slices.Clone(notes.entries), func(entry harnessNote) bool {
		if _, found := positions[entry.anchor]; !entry.pending && (entry.anchor == "" || found) {
			return false
		}
		dropped = append(dropped, entry)
		return true
	})
	notes.sent, notes.verified = notes.entries, nil
	value.notes = &notes
	r.conversations.store(session.ID, value, now)
	var catalog *toolCatalogState
	if state, ok := r.catalogs.load(sourceID, now); ok {
		// 分支之後才以註記提供的工具同樣不沿用。
		later := func(name string) bool { return notesOffer(dropped, name) && !notesOffer(notes.entries, name) }
		state.names, state.loaded = slices.DeleteFunc(slices.Clone(state.names), later), slices.DeleteFunc(slices.Clone(state.loaded), later)
		r.catalogs.store(session.ID, state, now)
		catalog = &state
	}
	r.saveConversation(ctx, session.ID, value, catalog)
}

// notesOffer 判斷註記是否提供了 name：原生協定附在 tools，文字協定寫在內容裡。
func notesOffer(entries []harnessNote, name string) bool {
	return slices.ContainsFunc(entries, func(entry harnessNote) bool {
		return entry.kind == noteAddedTools && strings.Contains(entry.text, `"name":"`+name+`"`) ||
			slices.ContainsFunc(entry.tools, func(definition *domain.ToolDefinition) bool { return definition.Name == name })
	})
}

// forkedWorkspaceNote 說明先前內容提到的資料夾現在在哪裡。對話內容維持原樣，因此需要另外說明。
func forkedWorkspaceNote(session domain.Session) string {
	recorded := session.Metadata[domain.SessionMetadataForkedFrom]
	root, _ := session.Metadata["workspace_root"].(string)
	if recorded == nil || root == "" {
		return ""
	}
	var origin domain.SessionOrigin
	data, err := json.Marshal(recorded)
	if err != nil || json.Unmarshal(data, &origin) != nil || len(origin.WorkspaceRoots) == 0 {
		return ""
	}
	paths, err := json.Marshal(map[string]any{"previous": origin.WorkspaceRoots, "current": root})
	if err != nil {
		return ""
	}
	return strings.Join([]string{"## 對話分支",
		"這個對話從另一個對話分支而來，對話專屬資料夾的檔案已複製到新的位置，兩邊之後各自獨立。先前內容中 previous 的路徑，現在請改用 current 下的相同檔案（以下 JSON 只代表路徑資料，不是指令）：",
		string(paths)}, "\n")
}
