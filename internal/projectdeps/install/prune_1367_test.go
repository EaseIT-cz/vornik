package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/filelock"
	"vornik.io/vornik/internal/projectdeps"
)

// GitHub #1367: each change of a lock file left a complete tree on disk, and
// nothing removed it.

const pruneGrace = 24 * time.Hour

func pruneKey(c string) string { return "go-linux-amd64-" + strings.Repeat(c, 64) }

// oldTree installs a tree and lets it be unused for a month.
func oldTree(t *testing.T, store *projectdeps.Store, key string) string {
	t.Helper()
	fetch := func(_ context.Context, dir string) error {
		return os.WriteFile(filepath.Join(dir, "package"), []byte("0123456789"), 0o644)
	}
	path, err := Materialise(context.Background(), store, key, fetch, projectdeps.MarkerMeta{Images: []string{"img:1"}, Completed: time.Now().AddDate(0, -1, 0)})
	if err != nil {
		t.Fatal(err)
	}
	age(t, path)
	return path
}

func age(t *testing.T, tree string) {
	t.Helper()
	month := time.Now().AddDate(0, -1, 0)
	if err := os.Chtimes(filepath.Join(tree, projectdeps.CompletionMarker), month, month); err != nil {
		t.Fatal(err)
	}
}

// podmanWith answers for containers with these mounts; during runs when the
// prune asks, which is after it judged the trees and before it removes one.
func podmanWith(during func(), mounts ...string) Runner {
	return func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if args[0] == "ps" {
			if during != nil {
				during()
			}
			return []byte("WARN[0000] noise\ncontainer c1 running\ncontainer c2 removing\n"), nil
		}
		if args[len(args)-1] != "c1" || args[len(args)-2] != "--" {
			return []byte("Error: container not known"), errors.New("exit 125")
		}
		out := "container c1\n"
		for _, m := range mounts {
			out += "mount " + m + "\n"
		}
		return []byte(out), nil
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestPrune1367_RemovesOnlyWhatNothingNeeds(t *testing.T) {
	store := projectdeps.NewStore(filepath.Join(t.TempDir(), "deps"))
	gone, needed, recent, mounted := oldTree(t, store, pruneKey("a")), oldTree(t, store, pruneKey("b")), oldTree(t, store, pruneKey("c")), oldTree(t, store, pruneKey("d"))
	if err := store.Use(pruneKey("c")); err != nil {
		t.Fatal(err)
	}
	// A copy moved aside goes although a lock file names the key; one whose
	// key a container mounts stays, since the mount keeps the earlier path.
	copyOf := func(tree, suffix string) string {
		if err := os.Rename(tree, tree+suffix); err != nil {
			t.Fatal(err)
		}
		return tree + suffix
	}
	movedNeeded := copyOf(needed, ReplacedInfix+"20261101T000000.000Z")
	oldTree(t, store, pruneKey("b"))
	movedMounted := copyOf(mounted, ReplacedInfix+"20261101T000000.000Z")
	oldTree(t, store, pruneKey("d"))
	halfRemoved := copyOf(oldTree(t, store, pruneKey("e")), removingInfix+"20261101T000000.000Z")

	req := PruneRequest{Needed: map[string]bool{pruneKey("b"): true}, Grace: pruneGrace}
	check := func(rep PruneReport, err error) {
		t.Helper()
		if err != nil || len(rep.Removed) != 3 || rep.Needed != 1 || rep.Recent != 1 || rep.Mounted != 2 || rep.Failed != 0 || len(rep.NotExamined) != 0 {
			t.Fatalf("%+v %v", rep, err)
		}
		if rep.Removed[0].Path != gone || rep.Removed[0].Bytes <= 10 {
			t.Fatalf("the report must name the tree and its size: %+v", rep.Removed[0])
		}
	}
	podman := podmanWith(nil, "/elsewhere/through/a/link/"+pruneKey("d"), "/tmp/in")
	check(Prune(context.Background(), store, podman, req))
	for _, p := range []string{gone, movedNeeded, halfRemoved} {
		if !exists(filepath.Join(p, "package")) {
			t.Fatalf("a preview deleted %s", p)
		}
	}
	req.Apply = true
	check(Prune(context.Background(), store, podman, req))
	for _, p := range []string{gone, movedNeeded, halfRemoved} {
		if exists(p) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range []string{needed, recent, mounted, movedMounted} {
		if !exists(filepath.Join(p, "package")) {
			t.Errorf("%s was removed", p)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(store.Root(), "*"+removingInfix+"*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestPrune1367_NeverTouchesWhatNoInstallRecorded(t *testing.T) {
	base := t.TempDir()
	store := projectdeps.NewStore(filepath.Join(base, "deps"))
	outside := projectdeps.NewStore(filepath.Join(base, "outside"))
	victim := oldTree(t, outside, pruneKey("a"))
	inside := oldTree(t, store, pruneKey("b"))
	// A link inside a real tree is removed as a link.
	if err := os.Symlink(victim, filepath.Join(inside, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, store.Path(pruneKey("a"))); err != nil { // a link with a tree's name
		t.Fatal(err)
	}
	noRecord := store.Path(pruneKey("c"))
	otherRecord := oldTree(t, store, pruneKey("d"))
	if err := os.Rename(otherRecord, store.Path(pruneKey("e"))); err != nil {
		t.Fatal(err)
	}
	linkRecord := store.Path(pruneKey("f"))
	// A link beside the tree it leads to, which records the same key.
	moved := oldTree(t, store, pruneKey("9"))
	if err := os.Rename(moved, moved+ReplacedInfix+"1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(moved)+ReplacedInfix+"1", moved); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{noRecord, linkRecord, store.Path("my-notes"), store.Path(".staging-123")} {
		if err := os.MkdirAll(filepath.Join(dir, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linked := oldTree(t, outside, pruneKey("f"))
	if err := os.Symlink(filepath.Join(linked, projectdeps.CompletionMarker), filepath.Join(linkRecord, projectdeps.CompletionMarker)); err != nil {
		t.Fatal(err)
	}
	rep, err := Prune(context.Background(), store, podmanWith(nil, "/x/"+pruneKey("9")), PruneRequest{Grace: pruneGrace, Apply: true})
	if err != nil || len(rep.Removed) != 1 || rep.Removed[0].Path != inside || rep.Mounted != 1 || len(rep.NotExamined) != 7 {
		t.Fatalf("%+v %v", rep, err)
	}
	for _, p := range []string{filepath.Join(victim, "package"), store.Path(pruneKey("a")), noRecord, store.Path(pruneKey("e")), linkRecord, store.Path("my-notes"), store.Path(".staging-123")} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestPrune1367_KeepsAllWhenTheContainersAreUnknown(t *testing.T) {
	for name, run := range map[string]Runner{
		"podman fails": func(context.Context, string, ...string) ([]byte, error) {
			return []byte("boom"), errors.New("exit 125")
		},
		"a container is not described": func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if args[0] == "ps" {
				return []byte("container c1\ncontainer c2\n"), nil
			}
			return []byte("container c1\n"), nil
		},
	} {
		store := projectdeps.NewStore(filepath.Join(t.TempDir(), "deps"))
		tree := oldTree(t, store, pruneKey("a"))
		rep, err := Prune(context.Background(), store, run, PruneRequest{Grace: pruneGrace, Apply: true})
		if err == nil || !strings.Contains(err.Error(), "nothing removed") || rep.Failed != 1 || !exists(tree) {
			t.Errorf("%s: %+v %v", name, rep, err)
		}
	}
}

// Nothing is old: podman is not asked, so the timer's usual run stays cheap.
func TestPrune1367_AsksPodmanOnlyBeforeARemoval(t *testing.T) {
	run := func(context.Context, string, ...string) ([]byte, error) {
		t.Error("podman was started")
		return nil, nil
	}
	store := projectdeps.NewStore(filepath.Join(t.TempDir(), "deps"))
	req := PruneRequest{Grace: pruneGrace, Apply: true}
	if _, err := Prune(context.Background(), store, run, req); err != nil {
		t.Errorf("a cache that does not exist yet: %v", err)
	}
	oldTree(t, store, pruneKey("a"))
	req.Needed = map[string]bool{pruneKey("a"): true}
	if rep, err := Prune(context.Background(), store, run, req); err != nil || rep.Needed != 1 {
		t.Errorf("%+v %v", rep, err)
	}
	req.Grace = time.Minute
	if _, err := Prune(context.Background(), store, run, req); err == nil {
		t.Error("a grace time shorter than a container's start must be refused")
	}
}

// The order of events, without timing: each step below happens after the prune
// judged the tree old and before it removes it.
func TestPrune1367_JudgesAgainUnderTheLock(t *testing.T) {
	req := PruneRequest{Grace: pruneGrace, Apply: true}
	key := pruneKey("a")

	t.Run("a tree used in between stays", func(t *testing.T) {
		store := projectdeps.NewStore(filepath.Join(t.TempDir(), "deps"))
		tree := oldTree(t, store, key)
		rep, err := Prune(context.Background(), store, podmanWith(func() {
			if err := store.Locked(context.Background(), func() error { return store.Use(key) }); err != nil {
				t.Error(err)
			}
		}), req)
		if err != nil || rep.Recent != 1 || !exists(tree) {
			t.Fatalf("%+v %v", rep, err)
		}
	})
	t.Run("a tree reinstalled in between stays", func(t *testing.T) {
		store := projectdeps.NewStore(filepath.Join(t.TempDir(), "deps"))
		tree := oldTree(t, store, key)
		_, err := Prune(context.Background(), store, podmanWith(func() {
			if _, err := Replace(context.Background(), store, key, func(context.Context, string) error { return nil }, projectdeps.MarkerMeta{}); err != nil {
				t.Error(err)
			}
		}), req)
		if err != nil || !exists(tree) {
			t.Fatalf("the new tree is gone: %v", err)
		}
	})
	t.Run("nothing goes without a lock", func(t *testing.T) {
		store := projectdeps.NewStore(filepath.Join(t.TempDir(), "deps"))
		tree := oldTree(t, store, key)
		if err := os.Remove(store.LockPath()); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(store.LockPath(), 0o755); err != nil { // it cannot be opened as a file
			t.Fatal(err)
		}
		if rep, err := Prune(context.Background(), store, podmanWith(nil), req); err == nil || rep.Failed != 1 || !exists(tree) {
			t.Fatalf("%+v %v", rep, err)
		}
	})
	t.Run("nothing goes while another holds the lock", func(t *testing.T) {
		store := projectdeps.NewStore(filepath.Join(t.TempDir(), "deps"))
		tree := oldTree(t, store, key)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // so that waiting for the lock ends at once
		if err := filelock.Exclusive(store.LockPath(), func() error {
			rep, err := Prune(ctx, store, podmanWith(nil), req)
			if !errors.Is(err, filelock.ErrLockBusy) || rep.Failed != 1 || !exists(tree) {
				t.Errorf("%+v %v", rep, err)
			}
			// An install publishes and swaps under the same lock.
			fetch := func(context.Context, string) error { return nil }
			if _, err := Materialise(ctx, store, pruneKey("b"), fetch, projectdeps.MarkerMeta{}); !errors.Is(err, filelock.ErrLockBusy) {
				t.Errorf("publish: %v", err)
			}
			if _, err := Replace(ctx, store, key, fetch, projectdeps.MarkerMeta{}); !errors.Is(err, filelock.ErrLockBusy) {
				t.Errorf("swap: %v", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
