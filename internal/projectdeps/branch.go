package projectdeps

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Git runs one read-only git command in dir. The caller supplies it: this
// package starts no process (process-spawn law).
type Git func(ctx context.Context, dir string, args ...string) ([]byte, error)

// Upstream is the branch of origin that a project's tasks may start from.
type Upstream struct {
	Tracked bool   // some tasks start from origin and not from the checkout
	Branch  string // "" is the checkout's current branch
}

// PlanStarts plans what the project's tasks can start from: the checkout, and
// origin's branch as the checkout last fetched it. The two differ whenever
// origin moved since the last refresh; reading only the checkout, an install
// answered "already installed" while every task failed (GitHub #1324). Equal
// keys give one plan. It fetches nothing. unread says why the branch could not be
// read; tasks then start from the checkout, or fail for that reason themselves.
func (r *Resolver) PlanStarts(ctx context.Context, git Git, projectRoot string, entries []Entry, up Upstream) (plans []Plan, unread error) {
	plans = r.Plan(projectRoot, entries)
	if !up.Tracked || len(entries) == 0 {
		return plans, nil
	}
	branch, commit, err := upstreamCommit(ctx, git, projectRoot, up.Branch)
	if err != nil {
		return plans, err
	}
	from := fmt.Sprintf("origin/%s at %.9s", branch, commit)
	for _, p := range r.plan(projectRoot, entries, from, func(path string) ([]byte, error) {
		return readCommitted(ctx, git, projectRoot, commit, path)
	}) {
		same := slices.IndexFunc(plans, func(have Plan) bool { return have.Problem == nil && p.Problem == nil && have.Key == p.Key })
		if same >= 0 {
			plans[same].From += " and " + from
			continue
		}
		if p.Problem != nil {
			p.Problem = fmt.Errorf("%s: %w", from, p.Problem)
		}
		plans = append(plans, p)
	}
	return plans, nil
}

func upstreamCommit(ctx context.Context, git Git, dir, branch string) (string, string, error) {
	if branch == "" {
		out, err := git(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
		branch = strings.TrimSpace(string(out))
		if err != nil || branch == "HEAD" {
			return "", "", errors.New("the checkout is on no branch: set workspace.refresh_branch")
		}
	}
	out, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch+"^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("the checkout has no origin/%s, which the project's tasks may start from: %w", branch, err)
	}
	return branch, strings.TrimSpace(string(out)), nil
}

// readCommitted is readProjectFile for a commit. A symbolic link is committed
// as a small file holding its target, so nothing outside the commit is read.
func readCommitted(ctx context.Context, git Git, dir, commit, path string) ([]byte, error) {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return nil, err
	}
	object := commit + ":" + filepath.ToSlash(rel)
	out, err := git(ctx, dir, "cat-file", "-s", object)
	if err != nil {
		return nil, fmt.Errorf("%s is not in the commit: %w", rel, err)
	}
	if size, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err != nil || size > maxProjectFileBytes {
		return nil, fmt.Errorf("%s is larger than %d MiB, or its size is unreadable", rel, maxProjectFileBytes>>20)
	}
	return git(ctx, dir, "cat-file", "blob", object)
}
