package datasubject

import (
	"context"
	"strings"
	"testing"
)

type fakeProfiles struct {
	row     ProfileRow
	written *ProfileRow
	refuse  bool // the guarded write finds the row changed
}

func (f *fakeProfiles) LoadProfile(_ context.Context, id string) (ProfileRow, error) {
	r := f.row
	r.OperatorID = id
	return r, nil
}

func (f *fakeProfiles) ApplyProfile(_ context.Context, prior ProfileRow, notes, structured string) (bool, error) {
	if f.refuse {
		return false, nil
	}
	f.written = &ProfileRow{OperatorID: prior.OperatorID, Notes: notes, Structured: structured}
	return true, nil
}

func profileExec(p *fakeProfiles) *Executor {
	return &Executor{Redact: &RedactDeps{Profiles: p, ApplyWithoutReview: true}}
}

var profileAction = Action{Table: TableOperatorProfile, RowID: "telegram:42", Disposition: DispositionRedact}

// GitHub #990 (GDPR design §4.28.7). Found at review (the design's as-built
// read: a shared profile link had no redaction path), observable at unit
// (the executor's decision on one action). The store's guard is pinned on
// both drivers by RunProfileRedactSuite.
func TestProfileRedact990_MasksTheSubjectAndKeepsTheRest(t *testing.T) {
	p := &fakeProfiles{row: ProfileRow{Notes: "Jane Doe is my accountant; call her Fridays",
		Structured: `{"tone":"terse","communication_style":"like Jane Doe"}`}}
	res := &ErasureResult{}
	profileExec(p).applyProfileRedact(context.Background(), profileAction, []string{"Jane Doe"}, res)
	if p.written == nil || len(res.Redacted) != 1 || len(res.Deferred) != 0 {
		t.Fatalf("written %+v, result %+v", p.written, res)
	}
	if strings.Contains(p.written.Notes, "Jane") || !strings.Contains(p.written.Notes, "call her Fridays") ||
		strings.Contains(p.written.Structured, "Jane") || !strings.Contains(p.written.Structured, `"tone":"terse"`) {
		t.Fatalf("written %+v", p.written)
	}
	r := res.Redacted[0]
	if r.Kind != TranscriptMasked || !r.Verified || !r.ReviewBypassed || r.BeforeHash == r.AfterHash {
		t.Fatalf("redacted %+v", r)
	}
}

func TestProfileRedact990_DefersAndWritesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		p   *fakeProfiles
		ids []string
	}{
		"no identifiers":       {&fakeProfiles{row: ProfileRow{Notes: "Jane Doe"}}, nil},
		"changed since loaded": {&fakeProfiles{row: ProfileRow{Notes: "Jane Doe"}, refuse: true}, []string{"Jane Doe"}},
		"not valid JSON":       {&fakeProfiles{row: ProfileRow{Structured: "{not json Jane Doe"}}, []string{"Jane Doe"}},
		"identifier survives":  {&fakeProfiles{row: ProfileRow{Notes: "ask Jane-Doe first", Structured: `{}`}}, []string{"Jane Doe"}},
	} {
		t.Run(name, func(t *testing.T) {
			res := &ErasureResult{}
			profileExec(c.p).applyProfileRedact(context.Background(), profileAction, c.ids, res)
			if c.p.written != nil || len(res.Redacted) != 0 || len(res.Deferred) != 1 {
				t.Fatalf("written %+v, result %+v", c.p.written, res)
			}
		})
	}
}

// Empty notes (the column default) are clean, not a failed floor: found by
// TestProfileRedact990_ExecuteRoutesTheAction (an empty structured deferred).
func TestProfileRedact990_EmptyColumnsAreClean(t *testing.T) {
	p := &fakeProfiles{row: ProfileRow{Notes: "", Structured: `{"communication_style":"like Jane Doe"}`}}
	res := &ErasureResult{}
	profileExec(p).applyProfileRedact(context.Background(), profileAction, []string{"Jane Doe"}, res)
	if p.written == nil || len(res.Redacted) != 1 || len(res.Deferred) != 0 {
		t.Fatalf("written %+v, result %+v", p.written, res)
	}
}

func TestProfileRedact990_NothingToMaskIsAVerifiedNoOp(t *testing.T) {
	p := &fakeProfiles{row: ProfileRow{Notes: "prefers short answers", Structured: `{"tone":"terse"}`}}
	res := &ErasureResult{}
	profileExec(p).applyProfileRedact(context.Background(), profileAction, []string{"Jane Doe"}, res)
	if p.written != nil || len(res.Redacted) != 1 || !res.Redacted[0].Verified || res.Redacted[0].ReviewBypassed {
		t.Fatalf("written %+v, result %+v", p.written, res)
	}
}

func TestProfileRedact990_WithoutTheStoreTheRefusalStands(t *testing.T) {
	e := &Executor{Redact: &RedactDeps{}}
	if got := e.deferredStoreReason(profileAction); got != reasonNoRedactionPath {
		t.Fatalf("reason = %q", got)
	}
	if got := profileExec(&fakeProfiles{}).deferredStoreReason(profileAction); got != "" {
		t.Fatalf("with the store: reason = %q", got)
	}
}

// Review is required unless --apply: no approver defers.
func TestProfileRedact990_ReviewRequired(t *testing.T) {
	p := &fakeProfiles{row: ProfileRow{Notes: "Jane Doe"}}
	e := &Executor{Redact: &RedactDeps{Profiles: p}}
	res := &ErasureResult{}
	e.applyProfileRedact(context.Background(), profileAction, []string{"Jane Doe"}, res)
	if p.written != nil || len(res.Deferred) != 1 {
		t.Fatalf("written %+v, result %+v", p.written, res)
	}
}

type profileIDs struct {
	ids []string
	err error
}

func (p profileIDs) Identifiers(context.Context, string) ([]string, error) { return p.ids, p.err }

// Through Execute: a REDACT on operator_profile routes to the profile
// redaction, and an identifier-read failure defers it (review 77dd F1).
func TestProfileRedact990_ExecuteRoutesTheAction(t *testing.T) {
	plan := &ErasurePlan{SubjectID: "subj-1", RequestID: "req-1", Actions: []Action{
		{Table: TableOperatorProfile, RowID: "telegram:42", Disposition: DispositionRedact, Exclusivity: SharedRow},
	}}
	p := &fakeProfiles{row: ProfileRow{Notes: "Jane Doe is my accountant"}}
	e := &Executor{Rows: &recordingDeleter{}, Artifacts: noArtifacts{},
		Redact: &RedactDeps{Profiles: p, ApplyWithoutReview: true, Identifiers: profileIDs{ids: []string{"Jane Doe"}}}}
	res, err := e.Execute(context.Background(), plan)
	if err != nil || len(res.Redacted) != 1 || p.written == nil || strings.Contains(p.written.Notes, "Jane") {
		t.Fatalf("result %+v, written %+v, err %v", res, p.written, err)
	}

	p2 := &fakeProfiles{row: ProfileRow{Notes: "Jane Doe"}}
	e.Redact = &RedactDeps{Profiles: p2, ApplyWithoutReview: true, Identifiers: profileIDs{err: context.DeadlineExceeded}}
	res, err = e.Execute(context.Background(), plan)
	if err != nil || len(res.Deferred) != 1 || p2.written != nil || !strings.Contains(res.Deferred[0].Reason, "identifiers could not be read") {
		t.Fatalf("result %+v, err %v", res, err)
	}
}
