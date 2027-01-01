package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"vornik.io/vornik/internal/filelock"
	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/safepath"
)

// MinPruneGrace covers the time between a step's choice of a tree and the
// moment its container shows up in podman's list (design §8.16.5).
const MinPruneGrace = time.Hour

// removingInfix marks a tree that a prune is deleting: <key>.removing-<time>.
const removingInfix = ".removing-"

// treeName is the name of a directory this package made: a cache key, alone or
// moved aside by Replace or Prune.
var treeName = regexp.MustCompile(`^([a-z]+-[A-Za-z0-9_-]+-[0-9a-f]{64})(\.(?:replaced|removing)-[0-9TZ.]+)?$`)

// PruneRequest says what a prune may remove.
type PruneRequest struct {
	Needed map[string]bool // the keys that lock files name
	Grace  time.Duration   // a tree installed or used within it stays
	Apply  bool            // false lists only
}

// PrunedTree is a tree that was removed, or would be.
type PrunedTree struct {
	Path    string
	Bytes   int64
	LastUse time.Time
}

// PruneReport counts every entry of the cache once.
type PruneReport struct {
	Examined    int          // 0 with an error: the cache was not looked at
	Removed     []PrunedTree // or would be, without Apply
	Needed      int          // named by a lock file
	Recent      int          // installed or used within the grace time
	Mounted     int          // mounted by a container
	Failed      int          // to be removed, and still there
	NotExamined []string     // entries without a record of an install, with the reason
}

// Prune removes installed trees that nothing needs (design §8.16.3). It keeps
// what it cannot judge, and an error means that something was not examined or
// not removed.
func Prune(ctx context.Context, store *projectdeps.Store, run Runner, req PruneRequest) (PruneReport, error) {
	var rep PruneReport
	if req.Grace < MinPruneGrace {
		return rep, fmt.Errorf("the grace time must be at least %s: a step that is starting may not show its container yet", MinPruneGrace)
	}
	if err := CheckOwner(store.Root()); err != nil {
		return rep, err
	}
	root, err := os.OpenRoot(store.Root())
	if errors.Is(err, os.ErrNotExist) {
		return rep, nil // nothing was ever installed
	}
	if err != nil {
		return rep, err
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return rep, err
	}

	cutoff := time.Now().Add(-req.Grace)
	var old []string
	for _, e := range entries {
		name := e.Name()
		if name == path.Base(store.LockPath()) {
			continue
		}
		rep.Examined++
		lastUse, err := examine(store, root, name)
		switch {
		case err != nil:
			rep.NotExamined = append(rep.NotExamined, fmt.Sprintf("%s: %v", name, err))
		case req.Needed[name]:
			rep.Needed++
		case lastUse.After(cutoff):
			rep.Recent++
		default:
			old = append(old, name)
		}
	}
	if len(old) == 0 {
		return rep, nil
	}
	mounted, err := containerMounts(ctx, run)
	if err != nil {
		rep.Failed = len(old)
		return rep, fmt.Errorf("nothing removed: the containers that may use %d old tree(s) could not be listed: %w", len(old), err)
	}
	var failed []error
	for _, name := range old {
		if mountsKey(mounted, treeName.FindStringSubmatch(name)[1]) {
			rep.Mounted++
			continue
		}
		tree, err := pruneTree(ctx, store, root, name, cutoff, req.Apply)
		switch {
		case err != nil:
			rep.Failed++
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		case tree == nil:
			rep.Recent++
		default:
			rep.Removed = append(rep.Removed, *tree)
		}
	}
	return rep, errors.Join(failed...)
}

// examine returns when the tree called name was installed or last used, or why
// it is not a tree that an install recorded.
func examine(store *projectdeps.Store, root *os.Root, name string) (time.Time, error) {
	if strings.HasPrefix(name, stagingPrefix) {
		return time.Time{}, errors.New("an install that is at work, or one that was killed")
	}
	m := treeName.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, errors.New("not the name of an installed tree")
	}
	if info, err := root.Lstat(name); err != nil {
		return time.Time{}, err
	} else if !info.IsDir() {
		return time.Time{}, errors.New("not a directory")
	}
	if _, err := safepath.JoinUnderRel(store.Root(), name); err != nil {
		return time.Time{}, err
	}
	if info, err := root.Lstat(path.Join(name, projectdeps.CompletionMarker)); err != nil {
		return time.Time{}, fmt.Errorf("no record of a complete install: %w", err)
	} else if !info.Mode().IsRegular() {
		return time.Time{}, errors.New("its record of the install is not a file")
	}
	meta, err := store.ReadMarker(name)
	if err != nil {
		return time.Time{}, err
	}
	if meta.Key != m[1] {
		return time.Time{}, fmt.Errorf("its record names another tree, %q", meta.Key)
	}
	return store.LastUse(name, meta)
}

// pruneTree removes one tree, or only measures it. nil without an error means
// that it was used in the meantime. The lock covers the decision and the
// rename; the deletion follows without it, so that no starting step waits.
func pruneTree(ctx context.Context, store *projectdeps.Store, root *os.Root, name string, cutoff time.Time, apply bool) (*PrunedTree, error) {
	tree := &PrunedTree{Path: store.Path(name), Bytes: treeBytes(root, name)}
	aside := name
	used := false
	decide := func() error {
		var err error
		if tree.LastUse, err = examine(store, root, name); err != nil {
			return err
		}
		if used = tree.LastUse.After(cutoff); used || !apply || strings.Contains(name, removingInfix) {
			return nil
		}
		aside = treeName.FindStringSubmatch(name)[1] + removingInfix + time.Now().UTC().Format(asideTime)
		return root.Rename(name, aside)
	}
	if !apply {
		if err := decide(); err != nil || used {
			return nil, err
		}
		return tree, nil
	}
	if err := filelock.ExclusiveContext(ctx, store.LockPath(), decide); err != nil || used {
		return nil, err
	}
	// The marker goes last: what a killed prune leaves is then still a recorded
	// tree, and the next prune finishes it.
	inside, err := fs.ReadDir(root.FS(), aside)
	if err != nil {
		return nil, err
	}
	for _, e := range inside {
		if e.Name() == projectdeps.CompletionMarker {
			continue
		}
		if err := root.RemoveAll(path.Join(aside, e.Name())); err != nil {
			return nil, err
		}
	}
	if err := root.RemoveAll(aside); err != nil {
		return nil, err
	}
	return tree, nil
}

// treeBytes sums the lengths of the regular files in the tree. What cannot be
// read counts nothing: the number informs, it decides nothing.
func treeBytes(root *os.Root, name string) int64 {
	var total int64
	_ = fs.WalkDir(root.FS(), name, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, infoErr := d.Info(); infoErr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// The output of both podman commands is read by line prefix: Runner returns
// podman's warnings in the same stream.
const (
	containerLine = "container "
	mountLine     = "mount "
)

// containerMounts returns the mount sources of every container of this user,
// running or not. A container can end between the two commands and fail the
// second, so the pair is tried three times.
func containerMounts(ctx context.Context, run Runner) (sources []string, err error) {
	for range 3 {
		if sources, err = listContainerMounts(ctx, run); err == nil {
			return sources, nil
		}
	}
	return nil, err
}

func listContainerMounts(ctx context.Context, run Runner) ([]string, error) {
	out, err := run(ctx, "podman", "ps", "--all", "--no-trunc", "--format", containerLine+"{{.ID}} {{.State}}")
	if err != nil {
		return nil, fmt.Errorf("podman ps: %w: %s", err, tailLines(string(out), 5))
	}
	var ids []string
	for _, line := range linesWith(containerLine, out) {
		id, state, _ := strings.Cut(line, " ")
		// A removal that was cut short leaves a container in this state for good
		// (seen on 2026-12-25, 18 days old). It has no process, cannot start
		// again, and inspect fails on it.
		if state != "removing" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// Podman puts nothing between two containers when a format holds a range.
	out, err = run(ctx, "podman", append([]string{"container", "inspect", "--format",
		`{{"\n"}}` + containerLine + `{{.Id}}{{range .Mounts}}{{"\n"}}` + mountLine + `{{.Source}}{{end}}`, "--"}, ids...)...)
	if err != nil {
		return nil, fmt.Errorf("podman container inspect: %w: %s", err, tailLines(string(out), 5))
	}
	if got := linesWith(containerLine, out); len(got) != len(ids) {
		return nil, fmt.Errorf("podman listed %d container(s) and described %d", len(ids), len(got))
	}
	return linesWith(mountLine, out), nil
}

func linesWith(prefix string, out []byte) []string {
	var found []string
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			found = append(found, strings.TrimSpace(rest))
		}
	}
	return found
}

// mountsKey reports whether a mount source is key's tree or a copy of it. A
// mount keeps the path it was started with after the tree was moved aside, and
// the cache's own path may be written through a link, so the name decides: a
// key is a content hash and appears nowhere else.
func mountsKey(sources []string, key string) bool {
	for _, src := range sources {
		if strings.Contains(src, key) {
			return true
		}
	}
	return false
}
