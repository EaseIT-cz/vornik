package ui

// GitHub #991 (GDPR design §4.26): a request's last free-text search skipped
// rows under a restriction that has been lifted since; the resolve page says
// so, never naming whose restriction it was.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/subjectresolve"
)

// liftedLinks adds lifted restrictions to the fake links store.
type liftedLinks struct {
	*fakeResolveLinks
	lifted []datasubject.Restriction
}

func (l liftedLinks) LiftedRestrictions(context.Context) ([]datasubject.Restriction, error) {
	return l.lifted, nil
}

func stalePage991(t *testing.T, lifted []datasubject.Restriction, searchedAt time.Time) string {
	t.Helper()
	f := newResolveFixture()
	if !searchedAt.IsZero() {
		f.audit.rows = append(f.audit.rows, &persistence.AdminAuditEntry{ID: "a1", Timestamp: searchedAt,
			Action: subjectresolve.ActionSearch, Target: resolveReq})
	}
	s := NewServer(
		WithRegulatoryLedgers(f.reqs, nil, nil, f.audit),
		WithSubjectResolution(f.kg, liftedLinks{fakeResolveLinks: f.links, lifted: lifted}, f.text, f.screen),
		WithOperatorCapability(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-operator"}}),
	)
	rec := resolveDo(s, http.MethodGet, resolvePath(resolveReq), nil, withAuthOff)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %d", rec.Code)
	}
	return rec.Body.String()
}

func TestSubjectResolve991_AStaleSearchSaysSo(t *testing.T) {
	T := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	spanning := []datasubject.Restriction{{SubjectID: "ds_other_person", RestrictedAt: T.Add(-time.Hour), LiftedAt: T.Add(24 * time.Hour)}}
	body := stalePage991(t, spanning, T)
	if !strings.Contains(body, "Rows under a restriction were not searched on 2026-12-01") ||
		!strings.Contains(body, "lifted on 2026-12-02") {
		t.Errorf("no stale banner:\n%s", body[:min(len(body), 400)])
	}
	if strings.Contains(body, "ds_other_person") {
		t.Error("the page named whose restriction it was")
	}
	if b := stalePage991(t, []datasubject.Restriction{{SubjectID: "x", RestrictedAt: T.Add(-3 * time.Hour), LiftedAt: T.Add(-time.Hour)}}, T); strings.Contains(b, "were not searched on") {
		t.Error("a restriction lifted before the search made it stale")
	}
	if b := stalePage991(t, spanning, time.Time{}); strings.Contains(b, "were not searched on") {
		t.Error("a request never searched was called stale")
	}
}
