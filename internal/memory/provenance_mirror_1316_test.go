package memory

import (
	"context"
	"testing"
)

// GitHub #1316 (found in production, 2026-12-24): the mirror kept 354 files out
// of a project that only the repository's own team reads, and retired every
// version it held, because the files are marked for customers' eyes. A project
// can now say that its readers may see marked files. The real mirror pass runs
// against a real upstream and clone; the store hooks are recorded.
func TestMirror_AProjectOfTheTeamKeepsMarkedFiles_1316(t *testing.T) {
	f := newProvFixture(t)
	f.upstreamCommit(t, "docs/marks/a-never.md", "---\ndisclosure: never\n---\n# Never\n")
	f.upstreamCommit(t, "docs/marks/b-excl.md", "---\ndisclosure: customer\ndisclosureExclude:\n    - \"## Secret\"\n---\n# Excl\n")
	f.upstreamCommit(t, "docs/marks/c-bad.md", "---\ndisclosure: [unclosed\n---\n# Bad\n")
	f.upstreamCommit(t, "docs/marks/d-open.md", "# Open\n")
	m := newMirrorFake()
	s := newMirrorSweeper(t, f, m, "docs/marks/")
	var calls *[]string
	s.Mirror, calls = withRetire(s.Mirror, nil)
	all := s.Mirror.Projects()
	marked := false
	s.Mirror.Projects = func() []MirrorProject {
		p := all[0]
		p.IncludeMarked = marked
		return []MirrorProject{p}
	}

	// Off, the default: as before.
	s.MirrorAll(context.Background())
	if got := ingestedPaths(m); got != "docs/marks/d-open.md" || len(*calls) != 3 {
		t.Fatalf("off: ingested %q, retired %v", got, *calls)
	}
	// The doctor can say so on every pass, not only the first after a start.
	if res := s.MirrorAll(context.Background()); res[0].Counts[MirrorKeptOut] != 3 || res[0].Counts[MirrorUnchanged] != 4 {
		t.Fatalf("off, second pass: counts %v, want 3 kept out", res[0].Counts)
	}
	// On: the marked files come in at the next pass, though the pass before
	// remembered them as kept out, and nothing is retired.
	*calls, marked = nil, true
	res := s.MirrorAll(context.Background())
	if got := ingestedPaths(m); got != "docs/marks/d-open.md,docs/marks/a-never.md,docs/marks/b-excl.md,docs/marks/c-bad.md" || len(*calls) != 0 {
		t.Fatalf("on: ingested %q, retired %v, counts %v", got, *calls, res[0].Counts)
	}
	if res[0].Counts[MirrorKeptOut] != 0 {
		t.Fatalf("on: counts %v, want none kept out", res[0].Counts)
	}
	// A second pass brings nothing in twice.
	if res = s.MirrorAll(context.Background()); res[0].Counts[MirrorIngested] != 0 || res[0].Counts[MirrorUnchanged] != 4 {
		t.Fatalf("on again: counts %v", res[0].Counts)
	}
	// Off again, after a restart: the marked files leave.
	s.mirrorSkips = mirrorSkipState{}
	marked = false
	s.MirrorAll(context.Background())
	if len(*calls) != 3 {
		t.Fatalf("off again: retired %v, want the three marked files", *calls)
	}
}
