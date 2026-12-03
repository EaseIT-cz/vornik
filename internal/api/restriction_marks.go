package api

import (
	"context"

	"vornik.io/vornik/internal/persistence"
)

// restrictionMarker answers which transcript rows are under an active Art 18
// restriction (persistence.SQLRestrictionScreen).
type restrictionMarker interface {
	RestrictedLinkedRows(ctx context.Context, table string, ids []string) (map[string]bool, error)
}

// SetRestrictionMarks lets an operator's read of a task thread mark the
// messages under an active Art 18 restriction (GitHub #989, GDPR design
// §4.27.2 item 3).
func (s *Server) SetRestrictionMarks(m restrictionMarker) { s.restrictionMarker = m }

// restrictedMessageIDs lists the restricted ids among msgs, or nil when no
// marker is wired or the lookup fails (logged; the operator still reads the
// rows).
func (s *Server) restrictedMessageIDs(ctx context.Context, msgs []*persistence.TaskMessage) []string {
	if s.restrictionMarker == nil || len(msgs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	got, err := s.restrictionMarker.RestrictedLinkedRows(ctx, persistence.TextTableTaskMessages, ids)
	if err != nil {
		s.logger.Warn().Err(err).Msg("task messages: restriction marks lookup failed; rows returned unmarked")
		return nil
	}
	var out []string
	for _, id := range ids {
		if got[id] {
			out = append(out, id)
		}
	}
	return out
}
