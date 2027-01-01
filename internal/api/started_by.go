package api

import (
	"context"
	"net/http"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/startedby"
)

// StartedByViewer decides what this caller may read of who started a task
// (GitHub #1224; 13-control-plane-web-ui.md, "who started a task"), for REST and
// the console: a person's name only with the right to read the accounts page.
func StartedByViewer(r *http.Request, isAdminKey func(string) bool) startedby.Viewer {
	v := startedby.Viewer{
		Names:    !IsAgentKey(r.Context()) && OperatorSurfaceAccessFor(r, isAdminKey, SurfaceOperatorAccounts) == OperatorSurfaceAllowed,
		Missions: MissionAccess(r, isAdminKey) == 0,
		Project:  func(projectID string) bool { return requestAllowsProject(r, projectID) },
	}
	if id := IdentityFromContext(r.Context()); id != nil && id.Extra != nil {
		v.UserID, _ = id.Extra[auth.ExtraSessionUserID].(string)
	}
	return v
}

func (s *Server) startedBy(ctx context.Context, r *http.Request, tasks ...*persistence.Task) map[string]startedby.Starter {
	return startedby.Resolver{Tasks: s.taskRepo, Keys: s.apiKeyRepo, People: s.featureIdentityRepo,
		Chats: s.chatAuditRepo, Reminders: s.reminderRepo}.For(ctx, StartedByViewer(r, s.isAdminClassKey), tasks...)
}
