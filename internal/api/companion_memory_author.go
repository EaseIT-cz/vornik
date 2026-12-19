package api

import (
	"errors"
	"strings"
)

// Authorship is who wrote a memory chunk, as the companion tools show it
// (memory design, amendment 2026-12-17; #1081). A chunk stores only the key
// id; the name is the key's current name, empty when the key is gone or
// belongs to another project. A chunk an agent wrote for a task names the
// task's creator as requested_by: that key asked for it, it did not write it.
type Authorship struct {
	Author        string `json:"author,omitempty"`
	AuthorID      string `json:"author_id,omitempty"`
	RequestedBy   string `json:"requested_by,omitempty"`
	RequestedByID string `json:"requested_by_id,omitempty"`
}

// NewAuthorship places a chunk's author key under author or requested_by.
func NewAuthorship(keyID, name string, requested bool) Authorship {
	switch {
	case keyID == "":
		return Authorship{}
	case requested:
		return Authorship{RequestedBy: name, RequestedByID: keyID}
	default:
		return Authorship{Author: name, AuthorID: keyID}
	}
}

// KeyID is the key behind the chunk, whether it wrote or requested it.
func (a Authorship) KeyID() string {
	if a.AuthorID != "" {
		return a.AuthorID
	}
	return a.RequestedByID
}

// errAuthorFilterOff refuses an author_id filter while attribution is
// switched off: ignoring it would silently widen a scoped query.
var errAuthorFilterOff = errors.New("author_id is unavailable: author attribution is switched off on this daemon (companion.author_attribution)")

// WithAuthorAttribution wires the companion.author_attribution switch, read
// on every request, so turning it off hides authorship at once (#1081).
func WithAuthorAttribution(on func() bool) ServerOption {
	return func(s *Server) { s.authorAttribution = on }
}

// authorAttributionOn reports whether authorship is shown and filterable
// (companion.author_attribution, default on). Off hides it on read as well
// as stopping new stamps. Without the wired switch it reads the server's
// config.
func (s *Server) authorAttributionOn() bool {
	if s == nil {
		return true
	}
	if s.authorAttribution != nil {
		return s.authorAttribution()
	}
	return s.config == nil || s.config.Companion.AuthorAttributionEnabled()
}

// shownAuthorship is a's authorship as results show it: empty when
// attribution is switched off.
func (s *Server) shownAuthorship(a Authorship) Authorship {
	if !s.authorAttributionOn() {
		return Authorship{}
	}
	return a
}

// authorFilter is the author_id filter to apply. With attribution off a
// filter is refused, never ignored: ignoring it would return every key's
// chunks to a caller who asked for one key's.
func (s *Server) authorFilter(authorID string) (string, error) {
	authorID = strings.TrimSpace(authorID)
	if authorID != "" && !s.authorAttributionOn() {
		return "", errAuthorFilterOff
	}
	return authorID, nil
}
