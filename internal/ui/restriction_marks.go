package ui

import (
	"context"
)

// restrictionMarker answers which rows of a transcript table are under an
// active Art 18 restriction (persistence.SQLRestrictionScreen).
type restrictionMarker interface {
	RestrictedLinkedRows(ctx context.Context, table string, ids []string) (map[string]bool, error)
}

// WithRestrictionMarks lets the console mark transcript rows under an active
// Art 18 restriction (GitHub #989, GDPR design §4.27.2 item 3). Both drivers.
func WithRestrictionMarks(m restrictionMarker) ServerOption {
	return func(s *Server) { s.restrictionMarker = m }
}

// restrictionMarks returns the restricted ids among ids, or nil when no
// marker is wired or the lookup fails: the console still shows the rows
// (it is the operator's view), so a failed lookup costs only the mark, and
// it is logged.
func (s *Server) restrictionMarks(ctx context.Context, table string, ids []string) map[string]bool {
	if s.restrictionMarker == nil || len(ids) == 0 {
		return nil
	}
	got, err := s.restrictionMarker.RestrictedLinkedRows(ctx, table, ids)
	if err != nil {
		s.logger.Warn().Err(err).Str("table", table).Msg("restriction marks: lookup failed; rows shown unmarked")
		return nil
	}
	return got
}
