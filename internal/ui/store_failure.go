package ui

import (
	"database/sql"
	"errors"
	"net/http"

	"vornik.io/vornik/internal/persistence"
)

// storeFailed answers 500 when err is anything but "no such row", so that an
// outage is not taken for a missing id (GitHub #1400). It reports whether it
// answered.
func (s *Server) storeFailed(w http.ResponseWriter, err error, action, id string) bool {
	if err == nil || errors.Is(err, persistence.ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
		return false
	}
	s.logger.Error().Err(err).Str("id", id).Msg("ui: " + action + " failed")
	httpError(w, http.StatusInternalServerError, "it could not be read; try again")
	return true
}
