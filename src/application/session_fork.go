package application

import (
	"AgenticService/src/domain"
	"AgenticService/src/ports"
	"context"
	"fmt"
	"regexp"
	"strings"
)

// forkedTitleNumber 是分支標題的編號；四位數以上較可能是年份等原有內容。
var forkedTitleNumber = regexp.MustCompile(` \(\d{1,3}\)$`)

// ForkSession 從既有對話建立分支，讓使用者換一個方向繼續而不影響原本的對話。工作進行中時不接受：
// 尚未完成的工作沒有明確的結尾，工作資料夾也可能正在寫入。
func (s *Service) ForkSession(ctx context.Context, sessionID string, input domain.ForkSessionInput) (domain.Session, error) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	engine, source, err := s.resolveSession(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	forker, ok := engine.(ports.SessionForkEngine)
	if !ok {
		return domain.Session{}, fmt.Errorf("%w: this agent cannot fork sessions", domain.ErrInvalidInput)
	}
	if s.hasActiveSession(source.ID) {
		return domain.Session{}, fmt.Errorf("%w: session has a queued or running run", domain.ErrConflict)
	}
	if err := s.ensureEphemeralProjectReady(ctx, source.ProjectID); err != nil {
		return domain.Session{}, err
	}
	if input.Title = strings.TrimSpace(input.Title); input.Title == "" {
		sessions, err := engine.ListSessions(ctx)
		if err != nil {
			return domain.Session{}, err
		}
		input.Title = forkedTitle(source.Title, sessions)
	}
	return forker.ForkSession(ctx, source.ID, input)
}

// forkedTitle 在原標題後加上編號，例如「月報 (2)」。編號不分介面語言，清單中也分得出是哪一個。
func forkedTitle(title string, sessions []domain.Session) string {
	used := make(map[string]bool, len(sessions))
	for _, session := range sessions {
		used[session.Title] = true
	}
	title = strings.TrimSpace(title)
	if base := forkedTitleNumber.ReplaceAllString(title, ""); base != "" {
		title = base
	}
	for number := 2; ; number++ {
		if candidate := fmt.Sprintf("%s (%d)", title, number); !used[candidate] {
			return candidate
		}
	}
}
