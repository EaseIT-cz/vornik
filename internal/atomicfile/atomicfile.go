// Package atomicfile replaces a file so that a reader sees the old content
// or the new, never part of one (GitHub #1223, #1231). It is a leaf package.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Write replaces path's content through a synced temporary file in the same
// directory and a rename. An existing file keeps its mode, a new one gets
// 0600. A symbolic link is followed: the file it points at is replaced, not
// the link.
func Write(path string, data []byte) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // a no-op once renamed
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write temp: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// WriteNew writes data to the first of name(1), name(2), … that does not exist
// yet, and returns that name. A backup named by the second would otherwise
// replace the one of a moment ago (GitHub #1548).
func WriteNew(name func(n int) string, data []byte, mode os.FileMode) (string, error) {
	for n := 1; ; n++ {
		path := name(n)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if os.IsExist(err) && n < 1000 {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err = f.Write(data); err == nil {
			err = f.Sync() // the file it backs up is replaced next
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path) // a part of a backup is none
			return "", err
		}
		return path, nil
	}
}
