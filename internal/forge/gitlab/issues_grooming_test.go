package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1137 (forge-provider-design.md §10.5b): the weekly grooming's calls.

// scopedFake keeps the labels of issue 7 as docs.gitlab.com/user/project/labels/
// describes a Premium instance: a new scoped label takes its siblings off.
func scopedFake(t *testing.T, labels ...string) (*Provider, *fakeGitLab, *[]string) {
	now := &labels
	p, f := newFake(t, nil)
	show := func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "state": "opened", "labels": *now})
	}
	f.routes = routes{
		"GET " + proj + "/issues/7": func(w http.ResponseWriter, _ *http.Request) { show(w) },
		"PUT " + proj + "/issues/7": func(w http.ResponseWriter, r *http.Request) {
			change := map[string]string{}
			_ = json.NewDecoder(r.Body).Decode(&change)
			if set, ok := change["labels"]; ok {
				*now = strings.Split(set, ",")
			}
			for _, l := range strings.Split(change["add_labels"], ",") {
				if l == "" {
					continue
				}
				key, _, scoped := strings.Cut(l, "::")
				*now = slices.DeleteFunc(*now, func(o string) bool { return o == l || scoped && strings.HasPrefix(o, key+"::") })
				*now = append(*now, l)
			}
			*now = slices.DeleteFunc(*now, func(o string) bool { return slices.Contains(strings.Split(change["remove_labels"], ","), o) })
			show(w)
		},
	}
	return p, f, now
}

func puts(f *fakeGitLab) (out []seen) {
	for _, c := range f.calls {
		if c.Method == http.MethodPut {
			out = append(out, c)
		}
	}
	return out
}

func TestMoveLabelGitLab1137(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct{ from, to string }{
		"scoped":   {"release::next", "release::current"},
		"ordinary": {"release:next", "release:current"},
	} {
		p, f, labels := scopedFake(t, "bug", tc.from)
		for range 2 { // a repeated run
			require.NoError(t, p.MoveLabel(ctx, repo1137, 7, tc.from, tc.to), name)
			require.Equal(t, []string{"bug", tc.to}, *labels, name)
		}
		require.Len(t, puts(f), 1, "%s: the second move wrote again", name)
		require.Equal(t, map[string]string{"add_labels": tc.to, "remove_labels": tc.from}, sent(t, puts(f)[0]), name)
	}

	// The label to take off is gone already: the other one is still added.
	p, _, labels := scopedFake(t, "bug")
	require.NoError(t, p.MoveLabel(ctx, repo1137, 7, "release::next", "release::current"))
	require.Equal(t, []string{"bug", "release::current"}, *labels)

	for _, bad := range [][2]string{{"a", "a"}, {"", "b"}, {"a", "b,c"}} {
		p, f, _ := scopedFake(t, "a")
		require.Error(t, p.MoveLabel(ctx, repo1137, 7, bad[0], bad[1]))
		require.Empty(t, f.calls)
	}
	p, _ = newFake(t, nil)
	require.Error(t, p.MoveLabel(ctx, repo1137, 7, "a", "b"), "an issue that cannot be read")
}

// GitLab would take a sibling off by itself, one that no list lets an agent remove.
func TestAScopedLabelTakesNoOtherOff1137(t *testing.T) {
	ctx := context.Background()
	for name, write := range map[string]func(*Provider) error{
		"add":  func(p *Provider) error { return p.AddLabels(ctx, repo1137, 7, []string{"bug", "priority::low"}) },
		"move": func(p *Provider) error { return p.MoveLabel(ctx, repo1137, 7, "bug", "priority::low") },
		"set": func(p *Provider) error {
			return p.SetLabels(ctx, repo1137, 7, []string{"priority::high", "priority::low"})
		},
		"add two of one scope": func(p *Provider) error { return p.AddLabels(ctx, repo1137, 7, []string{"team::a", "team::b"}) },
	} {
		p, f, labels := scopedFake(t, "priority::high")
		require.ErrorIs(t, write(p), forge.ErrLabelScope, name)
		require.Empty(t, puts(f), name)
		require.Equal(t, []string{"priority::high"}, *labels, name)
	}

	// The last :: ends the scope, so these three are apart; a label it has is no sibling.
	p, _, labels := scopedFake(t, "workflow::backend::review", "priority::low")
	require.NoError(t, p.AddLabels(ctx, repo1137, 7, []string{"priority::low", "team::a"}))
	require.Contains(t, *labels, "workflow::backend::review")
	require.NoError(t, noSibling([]string{"workflow::frontend::review"}, []string{"workflow::backend::review"}))
	require.Error(t, noSibling([]string{"workflow::backend::done"}, []string{"workflow::backend::review"}))
	require.Error(t, noSibling([]string{"release::next"}, []string{"Release::frozen"}))
	require.NoError(t, noSibling([]string{"release:current"}, []string{"release:next"}))
}

func TestCompareCommitGitLab1137(t *testing.T) {
	const full = "abc1234000000000000000000000000000000000"
	serve := func(id, base string) (*Provider, *fakeGitLab) {
		return newFake(t, routes{
			"GET " + proj: ok(`{"default_branch":"trunk"}`),
			"GET " + proj + "/repository/commits/abc1234": ok(`{"id":"` + id + `","message":"fix: #7 the tap\n\nbody"}`),
			"GET " + proj + "/repository/merge_base":      ok(`{"id":"` + base + `"}`),
		})
	}
	ctx := context.Background()
	p, f := serve(full, full)
	ev, err := p.CompareCommit(ctx, repo1137, "abc1234")
	require.NoError(t, err)
	require.True(t, ev.OnDefaultBranch())
	require.True(t, ev.Cites(7))
	require.False(t, ev.Cites(70))
	require.Equal(t, "trunk", ev.DefaultBranch)
	require.Contains(t, f.calls[len(f.calls)-1].Query, "refs%5B%5D=trunk&refs%5B%5D="+full)

	p, _ = serve(full, "fff0000000000000000000000000000000000000")
	ev, err = p.CompareCommit(ctx, repo1137, "abc1234")
	require.NoError(t, err)
	require.False(t, ev.OnDefaultBranch())

	p, _ = serve(full, "")
	ev, err = p.CompareCommit(ctx, repo1137, "abc1234")
	require.NoError(t, err)
	require.False(t, ev.OnDefaultBranch(), "no common commit")

	// GitLab also answers for a branch that is named like a commit.
	p, _ = serve("ddd0000000000000000000000000000000000000", "ddd0000000000000000000000000000000000000")
	_, err = p.CompareCommit(ctx, repo1137, "abc1234")
	require.ErrorContains(t, err, "no such commit")

	p, f = serve(full, full)
	for _, bad := range []string{"main", "abc", "../abc1234", ""} {
		_, err = p.CompareCommit(ctx, repo1137, bad)
		require.Error(t, err, bad)
	}
	require.Empty(t, f.calls)
	for _, gone := range []string{"", "/repository/commits/abc1234", "/repository/merge_base"} {
		p, f = serve(full, full)
		delete(f.routes, "GET "+proj+gone)
		_, err = p.CompareCommit(ctx, repo1137, "abc1234")
		require.Error(t, err, gone)
	}
}

func TestCloseIssueWithEvidenceGitLab1137(t *testing.T) {
	ctx := context.Background()
	for reason, says := range map[string]string{forge.CloseCompleted: "Closed as completed.", forge.CloseNotPlanned: "Closed as not planned."} {
		p, f, notes := closingFake(t, "opened")
		spec := forge.EvidenceClose{Reason: reason, Comment: "Shipped in abc1234.\n/label ~security", Key: "act-9"}
		for range 2 { // the approved action is retried
			require.NoError(t, p.CloseIssueWithEvidence(ctx, repo1137, 7, spec))
		}
		require.Len(t, *notes, 1)
		body := (*notes)[0]["body"].(string)
		require.Contains(t, body, says+"\n\nShipped in abc1234.\n"+`\/label ~security`)
		require.Len(t, puts(f), 1)
		require.Equal(t, map[string]string{"state_event": "close"}, sent(t, puts(f)[0]))
	}

	marker, _, err := forge.EvidenceComment(repo1137, 7, forge.EvidenceClose{Reason: forge.CloseCompleted, Comment: "x", Key: "act-9"})
	require.NoError(t, err)
	p, f, notes := closingFake(t, "closed", map[string]any{"body": marker, "author": map[string]any{"id": 5}})
	require.ErrorContains(t, p.CloseIssueWithEvidence(ctx, repo1137, 7, forge.EvidenceClose{Reason: forge.CloseCompleted, Comment: "x", Key: "act-9"}), "already closed")
	require.Len(t, *notes, 1)
	require.Empty(t, puts(f))

	calls := len(f.calls)
	for _, bad := range []forge.EvidenceClose{{Reason: "duplicate", Comment: "x", Key: "k"}, {Reason: forge.CloseCompleted, Key: "k"}, {Reason: forge.CloseCompleted, Comment: "x"}} {
		require.Error(t, p.CloseIssueWithEvidence(ctx, repo1137, 7, bad))
	}
	require.Len(t, f.calls, calls)
}
