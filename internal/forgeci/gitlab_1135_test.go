package forgeci

// GitHub #1135 (forge-provider-design.md §10.4a): a GitLab pipeline's
// terminal status is not final (a retry reruns the same id) and hooks
// arrive in any order, so the API decides the outcome, and a run that is
// running again records nothing. The run link is the provider's.

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
)

// scriptedReader answers FetchCIRun from a queue, so a test can model a
// pipeline that moves between ingests.
type scriptedReader struct {
	countingReader
	runs []forge.CIRun
	errs []error
}

func (s *scriptedReader) FetchCIRun(context.Context, string, int64) (forge.CIRun, error) {
	r, e := s.runs[0], s.errs[0]
	s.runs, s.errs = s.runs[1:], s.errs[1:]
	return r, e
}

type lastOutcome struct {
	markingOutcomes
	last *persistence.ForgeCIOutcome
	n    int
}

func (l *lastOutcome) Upsert(_ context.Context, o *persistence.ForgeCIOutcome) error {
	c := *o
	l.last, l.n = &c, l.n+1
	return nil
}

func TestRecord_RetryOverwritesAndRunningRecordsNothing_1135(t *testing.T) {
	store := &lastOutcome{}
	reader := &scriptedReader{
		runs: []forge.CIRun{{Conclusion: "failure"}, {}, {Conclusion: "success"}},
		errs: []error{nil, forge.ErrCIRunNotFinished, nil},
	}
	g := New(store, reader, Config{}, zerolog.Nop())
	ev := Run{ProjectID: "p", Repo: "acme/team/app", RunID: 7, Conclusion: "failure"}

	if out := g.Record(context.Background(), ev); out == nil || store.last.Conclusion != "failure" {
		t.Fatalf("first pass: %+v", store.last)
	}
	// A retry is running; the hook in hand is a stale terminal one.
	stale := ev
	stale.Conclusion = "failure"
	if out := g.Record(context.Background(), stale); out != nil || store.n != 1 {
		t.Fatalf("a run that is running again must record nothing: out %+v, %d upserts", out, store.n)
	}
	// The retry finishes: its outcome overwrites the first pass's.
	if out := g.Record(context.Background(), ev); out == nil || store.last.Conclusion != "success" || store.n != 2 {
		t.Fatalf("the retry's outcome must overwrite: %+v after %d upserts", store.last, store.n)
	}
}

func TestComment_UsesTheProvidersRunLink_1135(t *testing.T) {
	reader := &scriptedReader{
		runs: []forge.CIRun{{Conclusion: "failure", URL: "https://gitlab.example.org/acme/team/app/-/pipelines/7"}},
		errs: []error{nil},
	}
	c := &recordingCommenter{}
	g := New(&lastOutcome{}, reader, Config{}, zerolog.Nop()).WithCommenting(c, fixedDiscloser{})
	out := g.Record(context.Background(), Run{ProjectID: "p", Repo: "acme/team/app", RunID: 7, Number: 3, Conclusion: "failure"})
	if out == nil {
		t.Fatal("not recorded")
	}
	if _, err := g.Comment(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.body, "(https://gitlab.example.org/acme/team/app/-/pipelines/7)") || strings.Contains(c.body, "github.com") {
		t.Fatalf("the comment must link the provider's run page:\n%s", c.body)
	}
}
