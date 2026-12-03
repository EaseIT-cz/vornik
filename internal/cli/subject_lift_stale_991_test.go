package cli

// GitHub #991 (GDPR design §4.26 item 4): after a lift, the command names the
// requests whose newest search the lifted restriction made stale, closed and
// completed ones included, by state then id; ids and states only.

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

func TestStaleRequestsAfterLift991(t *testing.T) {
	T := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	res := datasubject.Restriction{SubjectID: "ds_b", RestrictedAt: T.Add(-time.Hour), LiftedAt: T.Add(48 * time.Hour)}
	search := func(req string, at time.Time) *persistence.AdminAuditEntry {
		return &persistence.AdminAuditEntry{Action: "subject.resolve.search", Target: req, Timestamp: at}
	}
	// Newest first, as the audit repository lists.
	searches := []*persistence.AdminAuditEntry{
		search("dsr_after", T.Add(50*time.Hour)), // searched again after the lift: not stale
		search("dsr_open", T.Add(time.Hour)),
		search("dsr_after", T),
		search("dsr_done", T.Add(2*time.Hour)),
		search("dsr_before", T.Add(-2*time.Hour)), // before the restriction: not stale
	}
	reqs := []datasubject.Request{
		{ID: "dsr_open", State: datasubject.StateVerified},
		{ID: "dsr_done", State: datasubject.StateClosed},
		{ID: "dsr_after", State: datasubject.StateVerified},
		{ID: "dsr_before", State: datasubject.StateVerified},
		{ID: "dsr_never", State: datasubject.StateVerified},
	}
	got := staleRequestsAfterLift(res, searches, reqs)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID+":"+string(r.State))
	}
	want := string(datasubject.StateClosed)
	if strings.Join(ids, ",") != "dsr_done:"+want+",dsr_open:"+string(datasubject.StateVerified) {
		t.Errorf("stale requests %v", ids)
	}
}
