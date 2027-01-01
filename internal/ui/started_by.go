package ui

import (
	"context"
	"net/http"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/startedby"
)

// startedBy says who started each task, as this viewer may read it (GitHub
// #1224; 13-control-plane-web-ui.md, "who started a task").
func (s *Server) startedBy(ctx context.Context, r *http.Request, tasks ...*persistence.Task) map[string]startedby.Starter {
	return startedby.Resolver{Tasks: s.taskRepo, Keys: s.apiKeyRepo, People: s.identityRepo,
		Chats: s.chatAudit, Reminders: s.reminderRepo}.For(ctx, api.StartedByViewer(r, s.isAdminKeyForSurface), tasks...)
}

// credentialUse says which rows of use per credential this viewer may see
// (GitHub #1407; adoption design, "Amendment 2026-12-25").
func (s *Server) credentialUse(r *http.Request) api.CredentialUse {
	if admin.IsAdminFromContext(r.Context()) {
		return api.CredentialUse{All: true}
	}
	return api.CredentialUseFor(r.Context(), r, s.isAdminKeyForSurface, s.identityRepo, s.logger)
}

// Starter is a list row's answer. The templates' own "index" serves status
// counts only.
func (d TasksData) Starter(taskID string) startedby.Starter { return d.StartedBy[taskID] }
