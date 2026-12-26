package application

import (
	"AgenticService/src/domain"
	"context"
	"fmt"
	"strings"
)

// sandboxRoots 回傳對話目前可以寫入的目錄，第一個是相對路徑的基準；屬於記憶體隔離專案時另外回傳專案 ID。
// leading 是後端內部流程（排程執行器）帶進來的沙箱，排在最前面。
func (s *Service) sandboxRoots(ctx context.Context, session domain.Session, leading []string) ([]string, string, error) {
	roots := []string{}
	for _, root := range leading {
		if root = strings.TrimSpace(root); root != "" {
			roots = appendUniqueString(roots, root)
		}
	}
	if session.ProjectID != "" {
		project, err := s.projects.Get(ctx, session.ProjectID)
		if err != nil {
			return nil, "", err
		}
		if project.Ephemeral {
			if s.ephemeralProjects == nil {
				return nil, "", fmt.Errorf("%w: memory-isolated project support is unavailable", domain.ErrConflict)
			}
			root, err := s.ephemeralProjects.Prepare(ctx, project.ID, project.RAMDiskSizeMB)
			if err != nil {
				return nil, "", fmt.Errorf("prepare memory-isolated project: %w", err)
			}
			return appendUniqueString(roots, root), project.ID, nil
		}
		for _, root := range project.SandboxRoots {
			roots = appendUniqueString(roots, root)
		}
	}
	// Session 私有工作目錄由後端建立，用來容納對話附件與未綁定 Project 的工作。
	// Project 根目錄仍排第一，確保相對路徑維持以 Project 為基準。
	if root, _ := session.Metadata["workspace_root"].(string); strings.TrimSpace(root) != "" {
		roots = appendUniqueString(roots, strings.TrimSpace(root))
	}
	return roots, "", nil
}

// RestoreFiles 把 runID 起由工具改動過的檔案還原到該 Run 之前；apply 為 false 時只回報會做什麼。
//
// 有 Run 在執行時拒絕：工具可能正在寫入同一批檔案。範圍以對話目前的工作目錄為準，
// 專案移除某個目錄之後，先前寫在那裡的檔案也不再能還原。
func (s *Service) RestoreFiles(ctx context.Context, sessionID, runID string, apply, includeChanged bool) (domain.FileRestore, error) {
	if s.fileHistory == nil {
		return domain.FileRestore{}, fmt.Errorf("%w: file history is unavailable", domain.ErrConflict)
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return domain.FileRestore{}, fmt.Errorf("%w: run_id is required", domain.ErrInvalidInput)
	}
	s.startMu.Lock()
	defer s.startMu.Unlock()
	_, session, err := s.resolveSession(ctx, sessionID)
	if err != nil {
		return domain.FileRestore{}, err
	}
	if s.hasActiveSession(session.ID) {
		return domain.FileRestore{}, fmt.Errorf("%w: session has a queued or running run", domain.ErrConflict)
	}
	roots, _, err := s.sandboxRoots(ctx, session, s.scheduledRoots(ctx, session))
	if err != nil {
		return domain.FileRestore{}, err
	}
	result, err := s.fileHistory.Restore(ctx, domain.FileRestoreInput{SessionID: session.ID, RunID: runID, Roots: roots, Apply: apply, IncludeChanged: includeChanged})
	if err == nil && apply {
		done := 0
		for _, file := range result.Files {
			if file.State == domain.FileRestoreDone {
				done++
			}
		}
		s.logger.Info("files restored by the user", "session_id", session.ID, "run_id", runID, "restore_id", result.RestoreID, "files", len(result.Files), "restored", done)
	}
	return result, err
}

// scheduledRoots 回傳建立這個對話的排程目前允許的目錄；不是排程建立的對話，或排程已刪除時沒有。
func (s *Service) scheduledRoots(ctx context.Context, session domain.Session) []string {
	scheduleID, _ := session.Metadata["schedule_id"].(string)
	if scheduleID == "" || s.schedules == nil {
		return nil
	}
	schedule, err := s.schedules.Get(ctx, scheduleID)
	if err != nil {
		return nil
	}
	return schedule.SandboxRoots
}
