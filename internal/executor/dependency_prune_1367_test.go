package executor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/filelock"
	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/projectdeps/install"
)

// GitHub #1367: a step chooses its dependency tree some time before its
// container shows that. The step here chooses after the prune judged the tree
// old and before it removes it; the prune sees no container.
func TestDependencyMounts1367_AChosenTreeIsNotPruned(t *testing.T) {
	e, _, _, _, _ := setup()
	task, plan, root := depsPlan(t, e)
	tree := installFor(t, e, root, plan.project.Dependencies, "img:1")
	store := projectdeps.NewStore(e.config.DependencyCacheDir)
	marker := filepath.Join(tree, projectdeps.CompletionMarker)
	prune := func(between func()) install.PruneReport {
		t.Helper()
		month := time.Now().AddDate(0, -1, 0)
		if err := os.Chtimes(marker, month, month); err != nil {
			t.Fatal(err)
		}
		rep, err := install.Prune(context.Background(), store, func(context.Context, string, ...string) ([]byte, error) {
			between()
			return nil, nil // no container
		}, install.PruneRequest{Grace: time.Hour, Apply: true})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	rep := prune(func() {
		if m, err := e.dependencyMounts(context.Background(), task, plan, "img:1"); err != nil || len(m) != 1 {
			t.Errorf("the step must get its tree: %v %v", m, err)
		}
	})
	if _, err := os.Stat(marker); err != nil || rep.Recent != 1 {
		t.Fatalf("the prune removed a tree that a starting step had chosen: %+v %v", rep, err)
	}
	// The other order: the step finds nothing installed, and waits for it.
	if rep := prune(func() {}); len(rep.Removed) != 1 {
		t.Fatalf("%+v", rep)
	}
	if _, err := e.dependencyMounts(context.Background(), task, plan, "img:1"); !errors.Is(err, projectdeps.ErrNotInstalled) {
		t.Fatalf("want the refusal that makes the task wait, got %v", err)
	}
}

// A use that cannot be recorded does not stop the step; the daemon log says it.
func TestDependencyMounts1367_UnrecordedUseIsLogged(t *testing.T) {
	e, _, _, _, _ := setup()
	var log bytes.Buffer
	e.logger = zerolog.New(&log)
	task, plan, root := depsPlan(t, e)
	installFor(t, e, root, plan.project.Dependencies, "img:1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := filelock.Exclusive(projectdeps.NewStore(e.config.DependencyCacheDir).LockPath(), func() error {
		if m, err := e.dependencyMounts(ctx, task, plan, "img:1"); err != nil || len(m) != 1 {
			t.Errorf("%v %v", m, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "could not be recorded") {
		t.Errorf("no warning: %s", log.String())
	}
}
