package api

import (
	"database/sql"
	"errors"
	"net/http"

	"vornik.io/vornik/internal/persistence"
)

// One answer for an id of another project and an id that does not exist: a
// refusal must not tell a caller that the id exists (GitHub #1400;
// 18-security-and-tenancy.md, "Amendment 2026-12-25 (#1400)").

func executionNotFound(w http.ResponseWriter) {
	respondError(w, http.StatusNotFound, "NOT_FOUND", "Execution not found")
}

func taskNotFound(w http.ResponseWriter) {
	respondError(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
}

func reminderNotFound(w http.ResponseWriter) {
	respondError(w, http.StatusNotFound, "NOT_FOUND", "reminder not found")
}

func isNotFound(err error) bool {
	return errors.Is(err, persistence.ErrNotFound) || errors.Is(err, sql.ErrNoRows)
}

// executionForCaller loads an execution that the caller may see. ok is false
// when it already answered.
func (s *Server) executionForCaller(w http.ResponseWriter, r *http.Request, id string) (exec *persistence.Execution, ok bool) {
	exec, err := s.executionRepo.Get(r.Context(), id)
	if err != nil && !isNotFound(err) {
		s.logger.Error().Err(err).Str("executionId", id).Str("path", r.URL.Path).Msg("failed to load execution")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to load execution")
		return nil, false
	}
	if err != nil || exec == nil || !requestAllowsProject(r, exec.ProjectID) {
		executionNotFound(w)
		return nil, false
	}
	return exec, true
}
