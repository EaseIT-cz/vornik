package forge

import (
	"context"
	"errors"
	"slices"
	"testing"

	forgeapi "vornik.io/vornik/internal/forge"
)

// headProvider is a provider that can name the change request's head now.
type headProvider struct {
	*fakeProvider
	head string
	err  error
}

func (p headProvider) HeadSHA(context.Context, string, int) (string, error) { return p.head, p.err }

var _ forgeapi.HeadReader = headProvider{}

// GitHub #1161: two pushes, A then B, whose deliveries cross. B's creates the
// review; A's, arriving last, moves the pending head back to A. The review
// read A and nobody read B.
func TestFetchDiff1161_CrossedDeliveriesReviewTheNewestHead(t *testing.T) {
	for name, c := range map[string]struct {
		head string
		err  error
		want string
	}{
		"the forge names the head":    {"sha-b", nil, "sha-b"},
		"the forge cannot be reached": {"", errors.New("503"), "sha-a"},
		"the forge names no head":     {"", nil, "sha-a"},
	} {
		prov := &fakeProvider{compareDiff: []byte("+x\n")}
		st := newSupersededState("sha-old", "sha-a")
		h := NewFetchDiffHandler(fakeResolver{p: headProvider{prov, c.head, c.err}}).WithReviewState(st)
		if _, err := h.Execute(context.Background(), incrementalTask(t, "sha-b", false)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if prov.gotCompareHead != c.want {
			t.Errorf("%s: compared up to %q, want %q", name, prov.gotCompareHead, c.want)
		}
	}
}

// laggingProvider compares commits of one line of history, oldest first, as
// GitHub does: nothing when head is behind base.
type laggingProvider struct {
	headProvider
	line     []string
	gitlab   bool // refuse a base that is not an ancestor, as GitLab does
	failures int  // fail the first n compares in passing
	compares [][2]string
}

func (p *laggingProvider) CompareDiff(_ context.Context, _, base, head string) ([]byte, error) {
	p.compares = append(p.compares, [2]string{base, head})
	if len(p.compares) <= p.failures {
		return nil, errors.New("502")
	}
	if p.gitlab && slices.Index(p.line, head) < slices.Index(p.line, base) {
		return nil, errors.New("not an ancestor")
	}
	if slices.Index(p.line, head) <= slices.Index(p.line, base) {
		return nil, nil
	}
	return []byte("+" + head + "\n"), nil
}

// Review a5b3 F1: the forge's read lags (a replica) and names a commit older
// than the delivery already recorded. The delivered commit is reviewed.
func TestFetchDiff1161_ALaggingForgeReadDoesNotLoseTheDelivery(t *testing.T) {
	for name, c := range map[string]struct {
		pending, job, forge, want string
		failures                  int
	}{
		"older than the pending head":  {"sha-2", "sha-1", "sha-1", "sha-2", 0},
		"older, and one compare fails": {"sha-2", "sha-1", "sha-1", "sha-2", 1},
		"older than the task's head":   {"", "sha-2", "sha-1", "sha-2", 0},
		"newer than the pending head":  {"sha-1", "sha-1", "sha-2", "sha-2", 0},
	} {
		for _, gitlab := range []bool{false, true} {
			prov := &laggingProvider{headProvider: headProvider{&fakeProvider{}, c.forge, nil}, line: []string{"sha-0", "sha-1", "sha-2"}, gitlab: gitlab, failures: c.failures}
			h := NewFetchDiffHandler(fakeResolver{p: prov}).WithReviewState(newSupersededState("sha-0", c.pending))
			if _, err := h.Execute(context.Background(), incrementalTask(t, c.job, false)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := prov.compares[len(prov.compares)-1]; got != [2]string{"sha-0", c.want} {
				t.Errorf("%s (gitlab %v): reviewed %v, want sha-0..%s", name, gitlab, got, c.want)
			}
		}
	}
}
