package projectarchive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1474: the timed deletion of an archived project removed records that a
// person had asked to keep (Art 18). It waits now, and says so in the log.
func TestRestricted1474_TheTimedDeletionWaits(t *testing.T) {
	deleter := &stubDeleter{restricted: persistence.RestrictedRecords{People: 2, Records: 7}, restrictedAt: time.Now().Add(-48 * time.Hour)}
	audit := &stubAudit{}
	s := newSweeperForDeleteTest(t, deleter, audit)
	var log bytes.Buffer
	s.cfg.Logger = zerolog.New(&log)

	s.sweepOnce(context.Background())

	if len(deleter.called) != 0 {
		t.Errorf("rows were deleted: %v", deleter.called)
	}
	if _, err := os.Stat(filepath.Join(s.cfg.ConfigDir, "projects", "doomed.yaml")); err != nil {
		t.Errorf("the project file is gone: %v", err)
	}
	if len(audit.rows) != 0 {
		t.Errorf("a waiting deletion wrote %d audit rows; the hourly tick would repeat them", len(audit.rows))
	}
	o, ok := s.LastOutcome("doomed")
	held := Restricted(o.Err)
	if !ok || held == nil || held.People != 2 || held.Records != 7 {
		t.Errorf("outcome = %+v, want the refusal with 7 records of 2 people", o)
	}
	for _, want := range []string{`"level":"warn"`, `"people":2`, `"records":7`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %s: %s", want, log.String())
		}
	}
}

// GitHub #1494: the wipe refuses what was restricted after the sweeper asked. The
// project then waits like one that was refused at once: a warning, no failure.
func TestRestricted1494_ARestrictionDuringTheWipe(t *testing.T) {
	deleter := &stubDeleter{err: &persistence.RestrictedError{RestrictedRecords: persistence.RestrictedRecords{People: 1, Records: 3, NewPeople: 1}}}
	audit := &stubAudit{}
	s := newSweeperForDeleteTest(t, deleter, audit)
	s.sweepOnce(context.Background())
	if o, ok := s.LastOutcome("doomed"); !ok || Restricted(o.Err) == nil || len(audit.rows) != 0 {
		t.Errorf("outcome = %+v, audit rows %d; want the refusal alone", o, len(audit.rows))
	}
	if _, err := os.Stat(filepath.Join(s.cfg.ConfigDir, "projects", "doomed.yaml")); err != nil {
		t.Errorf("the project file is gone: %v", err)
	}
	if !deleter.confirmed.IsZero() {
		t.Errorf("the wipe was told of a confirmation at %s; nobody confirmed", deleter.confirmed)
	}
}

func TestRestricted1474_AFailedCountStopsTheDeletion(t *testing.T) {
	deleter := &stubDeleter{restrictedErr: errors.New("database is locked")}
	s := newSweeperForDeleteTest(t, deleter, &stubAudit{})
	s.sweepOnce(context.Background())
	if len(deleter.called) != 0 {
		t.Errorf("rows were deleted without knowing whether a restriction covers them: %v", deleter.called)
	}
}

func TestRestricted1474_AConfirmedDeletionGoesOnAndIsAudited(t *testing.T) {
	deleter := &stubDeleter{restricted: persistence.RestrictedRecords{People: 2, Records: 7}, restrictedAt: time.Now().Add(-48 * time.Hour)}
	audit := &stubAudit{}
	s := newSweeperForDeleteTest(t, deleter, audit)
	p := testDeletableProject()
	p.Lifecycle.RestrictedDeletionConfirmedBy = "admin-1"

	if _, _, err := s.deleteProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if at, _ := p.ScheduledDeletion(); !deleter.confirmed.Equal(at) {
		t.Errorf("the wipe was told of a confirmation at %s, want %s", deleter.confirmed, at)
	}
	if len(deleter.called) != 1 || len(audit.rows) != 1 {
		t.Fatalf("deletions %v, audit rows %d; want one of each", deleter.called, len(audit.rows))
	}
	got := auditPayload(t, audit.rows[0])
	if got["restricted_people"] != 2.0 || got["restricted_records"] != 7.0 || got["restricted_confirmed_by"] != "admin-1" {
		t.Errorf("project.deleted = %v, want the numbers and who confirmed", got)
	}
}

// A confirmed deletion that failed is tried again. A restriction imposed since is
// not covered by the confirmation (review of #1474, 2026-12-26).
func TestRestricted1474_AConfirmationDoesNotCoverALaterRestriction(t *testing.T) {
	deleter := &stubDeleter{restricted: persistence.RestrictedRecords{People: 1, Records: 1}, restrictedAt: time.Now()}
	s := newSweeperForDeleteTest(t, deleter, &stubAudit{})
	p := testDeletableProject() // confirmed an hour ago
	p.Lifecycle.RestrictedDeletionConfirmedBy = "admin-1"
	if _, _, err := s.deleteProject(context.Background(), p); Restricted(err) == nil {
		t.Errorf("err = %v, want the refusal", err)
	}
	if len(deleter.called) != 0 {
		t.Errorf("rows were deleted: %v", deleter.called)
	}
}

// The confirmation was dated in whole seconds and read as one second later, so it
// covered what was restricted up to a second after it (review, 2026-12-26). It
// covers what is in force at that moment, and nothing later.
func TestRestricted1474_TheConfirmationEndsAtItsOwnMoment(t *testing.T) {
	patcher := &passthroughPatcher{}
	svc, _ := newServiceFixture(t, "p1", patcher)
	svc.Sweeper = newRecordingSweeper()
	before := time.Now()
	if _, err := svc.DeleteNowAndWait(context.Background(), "p1", true, time.Millisecond, "admin-1"); err != nil {
		t.Fatal(err)
	}
	after := time.Now()

	p := testDeletableProject()
	p.Lifecycle.RestrictedDeletionConfirmedBy = "admin-1"
	p.Lifecycle.ScheduledDeleteAt = lifecycleWritten(t, patcher, "scheduledDeleteAt")
	if _, due := p.ScheduledDeletion(); !due {
		t.Fatalf("the date %q is not readable", p.Lifecycle.ScheduledDeleteAt)
	}
	for name, tc := range map[string]struct {
		restrictedAt time.Time
		waits        bool
	}{"restricted before": {before, false}, "restricted right after": {after, true}} {
		t.Run(name, func(t *testing.T) {
			deleter := &stubDeleter{restricted: persistence.RestrictedRecords{People: 1, Records: 1}, restrictedAt: tc.restrictedAt}
			s := newSweeperForDeleteTest(t, deleter, &stubAudit{})
			_, _, err := s.deleteProject(context.Background(), p)
			if (Restricted(err) != nil) != tc.waits || (len(deleter.called) == 0) != tc.waits {
				t.Errorf("err = %v, deletions %v; want waiting = %v", err, deleter.called, tc.waits)
			}
		})
	}
}

// Delete-now without the confirmation changes no schedule and starts no sweep;
// with it, the project file names who confirmed.
func TestRestricted1474_DeleteNowAsksForTheConfirmation(t *testing.T) {
	patcher := &passthroughPatcher{}
	svc, _ := newServiceFixture(t, "p1", patcher)
	sweeper := newRecordingSweeper()
	svc.Sweeper = sweeper
	svc.RestrictedRecords = func(context.Context, string, time.Time) (persistence.RestrictedRecords, error) {
		return persistence.RestrictedRecords{People: 1, Records: 3}, nil
	}

	_, err := svc.DeleteNowAndWait(context.Background(), "p1", true, time.Millisecond, "")
	if held := Restricted(err); held == nil || held.Records != 3 {
		t.Fatalf("err = %v, want the refusal with 3 records", err)
	}
	if len(patcher.calls) != 0 || len(sweeper.swept) != 0 {
		t.Fatalf("the refusal changed the project file (%d) or started a sweep (%d)", len(patcher.calls), len(sweeper.swept))
	}

	if _, err := svc.DeleteNowAndWait(context.Background(), "p1", true, time.Millisecond, "admin-1"); err != nil {
		t.Fatal(err)
	}
	if got := confirmationWritten(t, patcher); got != "admin-1" {
		t.Errorf("confirmed by %q, want admin-1", got)
	}
}

// A confirmation is for one deletion: archiving, restoring and an unconfirmed
// delete-now remove it, or a later timed deletion would use it.
func TestRestricted1474_AConfirmationIsNotReused(t *testing.T) {
	ctx := context.Background()
	for name, act := range map[string]func(*LifecycleService) error{
		"archive": func(s *LifecycleService) error {
			_, err := s.Archive(ctx, "p1", ArchiveInput{Grace: time.Hour, Principal: "admin-1"})
			return err
		},
		"unarchive":  func(s *LifecycleService) error { return s.Unarchive(ctx, "p1") },
		"delete-now": func(s *LifecycleService) error { return s.ScheduleDeleteNow(ctx, "p1", true) },
	} {
		t.Run(name, func(t *testing.T) {
			patcher := &passthroughPatcher{}
			svc, _ := newServiceFixture(t, "p1", patcher)
			if err := act(svc); err != nil {
				t.Fatal(err)
			}
			if got := confirmationWritten(t, patcher); got != "" {
				t.Errorf("confirmation = %q, want it removed", got)
			}
		})
	}
}

func confirmationWritten(t *testing.T, p *passthroughPatcher) string {
	t.Helper()
	return lifecycleWritten(t, p, "restrictedDeletionConfirmedBy")
}

// lifecycleWritten is the value the first patch of lifecycle.<key> wrote.
func lifecycleWritten(t *testing.T, p *passthroughPatcher, key string) string {
	t.Helper()
	for _, call := range p.calls {
		for _, op := range call {
			if op.Path[len(op.Path)-1] == key {
				return fmt.Sprint(op.Value)
			}
		}
	}
	t.Fatalf("no patch writes or removes %s", key)
	return ""
}
