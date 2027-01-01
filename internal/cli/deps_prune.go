package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/projectdeps/install"
)

// runDepsPrune removes, or lists, the trees that nothing needs any more (design
// §8.16, GitHub #1367). ins is every active project that declares dependencies.
// A tree does not say whose it is, so one project that cannot be read keeps them
// all.
func runDepsPrune(ctx context.Context, cache depsCache, ins []depsInstallInput, grace time.Duration, apply bool, run install.Runner, out io.Writer) error {
	unread := cache.Unread
	needed := map[string]bool{}
	for _, in := range ins {
		if err := neededTrees(ctx, in, needed); err != nil {
			unread = append(unread, fmt.Errorf("project %s: %w", in.ProjectID, err))
		}
	}
	if len(unread) > 0 {
		return fmt.Errorf("nothing removed from %s, and no tree was examined: any of them may belong to what could not be read:\n%w", cache.Dir, errors.Join(unread...))
	}
	rep, err := install.Prune(ctx, projectdeps.NewStore(cache.Dir), run, install.PruneRequest{Needed: needed, Grace: grace, Apply: apply})
	if err != nil && rep.Examined == 0 {
		return fmt.Errorf("nothing removed from %s, and no tree was examined: %w", cache.Dir, err)
	}
	verb := "would remove"
	if apply {
		verb = "removed"
	}
	var total int64
	for _, t := range rep.Removed {
		total += t.Bytes
		_, _ = fmt.Fprintf(out, "%s  %s  %s  last used %s\n", verb, t.Path, humanBytes(t.Bytes), t.LastUse.Format("2006-01-02 15:04 MST"))
	}
	for _, e := range rep.NotExamined {
		_, _ = fmt.Fprintf(out, "not examined  %s\n", e)
	}
	_, _ = fmt.Fprintf(out, "dependency cache %s, %d entries: %s %d tree(s), %s; kept %d that lock files name, %d used in the last %s, %d mounted by a container, %d that failed; %d not examined\n",
		cache.Dir, rep.Examined, verb, len(rep.Removed), humanBytes(total), rep.Needed, rep.Recent, grace, rep.Mounted, rep.Failed, len(rep.NotExamined))
	if !apply && len(rep.Removed) > 0 {
		_, _ = fmt.Fprintln(out, "preview only — use --apply to delete.")
	}
	return err
}

// installAllAndPrune is the timer's run. It prunes also when an install failed:
// on a full disk that is what lets the next one succeed.
func (c depsCache) installAllAndPrune(ctx context.Context, ins []depsInstallInput, run install.Runner, out io.Writer) error {
	return errors.Join(
		runDepsInstallAll(ctx, ins, run, out),
		runDepsPrune(ctx, c, ins, defaultPruneGrace, true, run, out))
}

// neededTrees adds the keys that the project's lock files name: those of its
// checkout and origin's branch, and those of each task that still has a
// checkout, because no install could bring that task's tree back.
func neededTrees(ctx context.Context, in depsInstallInput, needed map[string]bool) error {
	if in.Problem != nil {
		return in.Problem
	}
	resolver := projectdeps.NewResolver(projectdeps.NewStore(in.CacheDir), "")
	plans, unread := resolver.PlanStarts(ctx, memory.SpawnGitRunner, in.ProjectRoot, in.Entries, in.Upstream)
	problems := []error{unread}
	worktrees := filepath.Join(in.ProjectRoot, ".worktrees")
	tasks, err := os.ReadDir(worktrees)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		problems = append(problems, err)
	}
	for _, task := range tasks {
		for _, p := range resolver.Plan(filepath.Join(worktrees, task.Name()), in.Entries) {
			// An older commit without the lock file needs no tree.
			if !errors.Is(p.Problem, os.ErrNotExist) {
				plans = append(plans, p)
			}
		}
	}
	for _, p := range plans {
		if p.Problem != nil {
			problems = append(problems, fmt.Errorf("%s: %w", p.LockfilePath, p.Problem))
			continue
		}
		needed[p.Key] = true
	}
	return errors.Join(problems...)
}
