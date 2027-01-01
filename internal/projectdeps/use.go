package projectdeps

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/filelock"
)

// A tree is about to be used from the moment a step chooses it, some time
// before a container shows that. `vornikctl deps prune` must not remove it in
// between, so every choice is recorded, under the lock that a prune takes
// before it removes anything (design §8.16.5, GitHub #1367).

// LockPath is the cache's lock file. It is held for moments, never during a
// download or a deletion.
func (s *Store) LockPath() string { return filepath.Join(s.root, ".vornik-deps.lock") }

// Locked runs fn under the cache's lock. Where a lock cannot be taken at all,
// fn runs without: a prune refuses there, so nothing is removed. It returns an
// error without running fn only when ctx ends while another holder has it.
func (s *Store) Locked(ctx context.Context, fn func() error) error {
	return filelock.WithExclusiveContext(ctx, s.LockPath(), fn)
}

// Use records that an installed key is needed now. The caller holds the lock.
// The record is the modification time of the marker.
func (s *Store) Use(key string) error {
	now := time.Now()
	return os.Chtimes(filepath.Join(s.Path(key), CompletionMarker), now, now)
}

// LastUse is when key was installed or last used, whichever is later.
func (s *Store) LastUse(key string, meta MarkerMeta) (time.Time, error) {
	info, err := os.Lstat(filepath.Join(s.Path(key), CompletionMarker))
	if err != nil {
		return time.Time{}, err
	}
	if meta.Completed.After(info.ModTime()) {
		return meta.Completed, nil
	}
	return info.ModTime(), nil
}

// Choose is Plan and Mounts for a step that is about to start: it records the
// use of every tree it returns. unrecorded says why that failed; the mounts are
// good all the same.
func (r *Resolver) Choose(ctx context.Context, project, projectRoot string, entries []Entry, image string) (mounts []Mount, unrecorded, err error) {
	choose := func() { mounts, err = r.Mounts(project, r.Plan(projectRoot, entries), image) }
	chosen := false
	unrecorded = r.store.Locked(ctx, func() error {
		choose()
		chosen = true
		for _, m := range mounts {
			if useErr := r.store.Use(filepath.Base(m.HostPath)); useErr != nil {
				return useErr
			}
		}
		return nil
	})
	if !chosen {
		choose()
	}
	return mounts, unrecorded, err
}
