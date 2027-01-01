package artifacts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/safepath"
)

// This file is the only translation from an artifact row to its stored file
// (15-artifact-store.md §15; GitHub #1423, #1424). A row's storage_path is a
// local path on every backend; on S3 no file is there.

// EmailInboundDir is the folder under the base path that holds the attachments
// of incoming e-mails, one folder for each project. They are local files on
// every backend.
const EmailInboundDir = "email-inbound"

// ErrOutsideStore refuses a storage_path that is in none of the folders the
// store may read and delete in.
var ErrOutsideStore = errors.New("artifacts: the path is outside the folders of the artifact store")

// WithLocalDirs names further folders whose files the project's rows may
// name: the project's own e-mail attachment folder, when it is not under the
// base path. The files there are local on every backend.
func WithLocalDirs(dirs func(projectID string) []string) StoreOption {
	return func(s *Store) { s.localDirs = dirs }
}

// location is where a row's file may be: the backend's key, a local path,
// both, or neither (a row without a file).
type location struct{ key, local string }

func (s *Store) locate(projectID, storagePath string) (location, error) {
	p := strings.TrimSpace(storagePath)
	if p == "" || (strings.HasSuffix(p, "://inline") && !filepath.IsAbs(p)) {
		return location{}, nil
	}
	refused := fmt.Errorf("%w: %s", ErrOutsideStore, p)
	if rel, ok := relUnder(s.basePath, p); ok {
		if err := assertUnderBase(s.basePath, p); err != nil { // a link inside leads out
			return location{}, refused
		}
		return location{key: filepath.ToSlash(rel), local: p}, nil
	}
	if s.localDirs != nil {
		for _, dir := range s.localDirs(projectID) {
			if filepath.Clean(dir) == string(filepath.Separator) {
				continue // the root of the disk bounds nothing
			}
			if _, ok := relUnder(dir, p); ok && assertUnderBase(dir, p) == nil {
				return location{local: p}, nil
			}
		}
	}
	switch {
	case s.usesLocalBackend() && assertUnderBase(s.basePath, p) == nil: // the same folder through another link
		return location{local: p}, nil
	case !s.usesLocalBackend() && !filepath.IsAbs(p): // the row holds the key itself
		if key := filepath.ToSlash(filepath.Clean(p)); key != "." && key != ".." && !strings.HasPrefix(key, "../") {
			return location{key: key}, nil
		}
	}
	return location{}, refused
}

// relUnder returns path relative to base, comparing names only. The store
// records paths under the resolved base, so both spellings of it count.
func relUnder(base, path string) (string, bool) {
	abs, err := filepath.Abs(path)
	if err != nil || base == "" {
		return "", false
	}
	bases := []string{base}
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		bases = append(bases, resolved)
	}
	for _, b := range bases {
		if b, err = filepath.Abs(b); err != nil {
			continue
		}
		rel, err := filepath.Rel(b, abs)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel, true
		}
	}
	return "", false
}

// CheckPath reports whether the store may read and delete the file a row of
// the project names. A row without a file passes.
func (s *Store) CheckPath(projectID, storagePath string) error {
	_, err := s.locate(projectID, storagePath)
	return err
}

// OpenFile opens the file a row names: from the backend, and otherwise from
// the local disk. ErrNotFound when neither has it.
func (s *Store) OpenFile(ctx context.Context, projectID, storagePath string) (io.ReadCloser, error) {
	loc, err := s.locate(projectID, storagePath)
	if err != nil {
		return nil, err
	}
	if loc.key != "" {
		rc, err := s.backend.Get(ctx, loc.key)
		if err == nil || !errors.Is(err, ErrNotFound) {
			return rc, err
		}
	}
	if loc.local == "" {
		return nil, ErrNotFound
	}
	f, err := os.Open(loc.local)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// RemoveFile deletes the file a row names, from the backend and from the local
// disk, and reports whether there was one. After an error the file may still
// exist: the row must stay.
func (s *Store) RemoveFile(ctx context.Context, projectID, storagePath string) (removed bool, err error) {
	loc, err := s.locate(projectID, storagePath)
	if err != nil {
		if s.usesLocalBackend() && filepath.IsAbs(storagePath) {
			if _, statErr := os.Lstat(storagePath); errors.Is(statErr, fs.ErrNotExist) {
				return false, nil // local storage, and nothing is there
			}
		}
		return false, err
	}
	if loc.key != "" && !s.usesLocalBackend() {
		there, err := s.backend.Exists(ctx, loc.key)
		if err != nil {
			return false, err
		}
		if there {
			if err := s.backend.Delete(ctx, loc.key); err != nil {
				return false, err
			}
			removed = true
		}
	}
	if loc.local != "" {
		switch err := os.Remove(loc.local); {
		case err == nil:
			removed = true
		case !errors.Is(err, fs.ErrNotExist):
			return removed, err
		}
	}
	return removed, nil
}

// CountFiles reports how many of the paths have a file. On S3 it lists the
// project's objects once; an error means that it could not count.
func (s *Store) CountFiles(ctx context.Context, projectID string, storagePaths []string) (int, error) {
	objects := map[string]bool{}
	if !s.usesLocalBackend() && len(storagePaths) > 0 {
		if err := s.backend.List(ctx, projectID+"/", func(o ObjectInfo) error {
			objects[o.Key] = true
			return nil
		}); err != nil {
			return 0, fmt.Errorf("artifacts: list the project's files: %w", err)
		}
	}
	n := 0
	for _, p := range storagePaths {
		loc, err := s.locate(projectID, p)
		if err != nil {
			continue // RemoveFile refuses it, or finds nothing there
		}
		there := objects[loc.key]
		if !there && loc.local != "" {
			_, err := os.Lstat(loc.local)
			there = err == nil
		}
		if there {
			n++
		}
	}
	return n, nil
}

// FileSource is a store that finds the file a row names. *Store implements it.
type FileSource interface {
	OpenFile(ctx context.Context, projectID, storagePath string) (io.ReadCloser, error)
}

// LocalFile is the one reader for code that needs a path: it returns
// storagePath itself when the file is there, and otherwise a temporary copy
// from source (nil: no store). The caller calls done when it has read the
// file. It checks nothing about a path that exists: a caller whose path comes
// from a model or a request confines it first.
func LocalFile(ctx context.Context, source FileSource, projectID, storagePath string) (path string, done func(), err error) {
	fi, err := os.Stat(storagePath)
	if err == nil {
		if !fi.Mode().IsRegular() {
			return "", nil, fmt.Errorf("artifacts: %s is not a file", filepath.Base(storagePath))
		}
		return storagePath, func() {}, nil
	}
	if source == nil {
		return "", nil, err
	}
	rc, err := source.OpenFile(ctx, projectID, storagePath)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = rc.Close() }()
	dir, err := os.MkdirTemp("", "vornik-artifact-*") // 0700
	if err != nil {
		return "", nil, err
	}
	done = func() { _ = os.RemoveAll(dir) }
	path = filepath.Join(dir, filepath.Base(storagePath))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = io.Copy(f, rc)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		done()
		return "", nil, fmt.Errorf("artifacts: copy %s: %w", filepath.Base(storagePath), err)
	}
	return path, done, nil
}

// removeLocalTree deletes <base>/<parts...> on the local disk and reports how
// many files it held. A link is removed, never followed.
func (s *Store) removeLocalTree(parts ...string) (int, error) {
	base := s.basePath
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	dir := filepath.Join(append([]string{base}, parts...)...)
	if err := safepath.AssertUnder(base, filepath.Dir(dir)+string(filepath.Separator)+"x"); err != nil {
		return 0, err
	}
	n := 0
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return 0, err
	}
	return n, nil
}

// DeleteAttachmentFiles removes the files that the project's rows name in its
// own attachment folder outside the base path (WithLocalDirs). The folder is
// the operator's and stays. Project deletion calls it while the rows exist.
func (s *Store) DeleteAttachmentFiles(ctx context.Context, projectID string) (int, error) {
	if s == nil || s.repo == nil || s.localDirs == nil || len(s.localDirs(projectID)) == 0 {
		return 0, nil
	}
	const page = 500
	n, failed, firstErr := 0, 0, error(nil)
	for offset := 0; ; offset += page {
		rows, err := s.repo.List(ctx, persistence.ArtifactFilter{ProjectID: &projectID, PageSize: page, Offset: offset})
		if err != nil {
			return n, err
		}
		for _, a := range rows {
			if loc, err := s.locate(projectID, a.StoragePath); err != nil || loc.key != "" || loc.local == "" {
				continue // DeleteProjectArtifacts removes the rest by folder
			}
			removed, err := s.RemoveFile(ctx, projectID, a.StoragePath)
			if err != nil {
				if failed++; firstErr == nil {
					firstErr = err
				}
			}
			if removed {
				n++
			}
		}
		if len(rows) < page {
			if failed > 0 {
				return n, fmt.Errorf("%d attachment files remain, the first: %w", failed, firstErr)
			}
			return n, nil
		}
	}
}
