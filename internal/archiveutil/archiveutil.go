// Package archiveutil holds the tar.gz packaging + safe-extraction
// helpers shared by vornikctl backup/restore (internal/cli/backup.go)
// and the support-report bundle builder (internal/api +
// internal/cli/support_report.go).
//
// Why a shared package: both surfaces need identical tar.gz semantics
// and, critically, the SAME path-traversal / symlink guards on
// extraction. The support-report design (https://docs.vornik.io
// support-report-design.md §4.1 / §7) calls for reusing backup.go's
// tarGzDir + safe-path patterns rather than duplicating them; this
// package is that shared spot. Duplicating the guards risks one copy
// drifting from the other and re-opening a Zip-Slip hole.
package archiveutil

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"vornik.io/vornik/internal/safepath"
)

const (
	defaultMaxExtractEntries = 100_000
	defaultMaxExtractBytes   = 10 << 30
)

// ExtractLimits bounds the resources consumed while expanding an archive.
type ExtractLimits struct {
	MaxEntries int
	MaxBytes   int64
}

// CopyFile copies the one file src to dst preserving mode bits. The caller
// chose both paths, so links in them are followed. Parent directories of dst
// are created as needed. An existing file at dst is replaced, not written
// into: git keeps its objects without the right to write, and a link at dst
// must not carry the write elsewhere.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	dir, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return writeFile(dir, filepath.Base(dst), in, info.Mode())
}

// writeFile puts in's content into a new file name of dir, in place of what
// was there.
func writeFile(dir *os.Root, name string, in io.Reader, mode os.FileMode) error {
	if err := dir.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	out, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	_ = out.Chmod(mode)
	return out.Close()
}

// beforeCopy is a test's seam: CopyDir calls it between the look at an entry
// and its opening.
var beforeCopy = func(string) {}

// Written is called for each file that CopyDir wrote, with its open folder and
// its name, and for each directory after its content, with the name ".".
type Written func(dir *os.Root, name string) error

// CopyDir recursively copies src to dst. Only regular files and directories
// are copied: symlinks are skipped, and so are sockets, pipes and devices,
// which have no content. Something below src that goes away meanwhile is
// skipped too, because a backup copies the folders of a running daemon. A
// copied directory is always writable for its owner, or its files could not be
// copied into it. written may be nil.
//
// An agent can write below both folders, also during the copy (#1405). So src
// and dst themselves may be links, but none below them is followed: each
// folder is entered from the open folder above it, and what was opened must be
// what the look before saw. A link where a folder belongs in dst is replaced;
// its target stays as it is.
func CopyDir(src, dst string, written Written) error {
	from, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	info, err := from.Stat(".")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()|0o700); err != nil {
		return err
	}
	to, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	return CopyRoot(from, to, written)
}

// CopyRoot is CopyDir for two folders that the caller has open.
func CopyRoot(from, to *os.Root, written Written) error {
	if written == nil {
		written = func(*os.Root, string) error { return nil }
	}
	return copyTree(from, to, written)
}

func copyTree(from, to *os.Root, written Written) error {
	entries, err := fs.ReadDir(from.FS(), ".")
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // the open folder was removed
		return fmt.Errorf("read %s: %w", from.Name(), err)
	}
	for _, e := range entries {
		if err := copyEntry(from, to, e.Name(), written); err != nil {
			return err
		}
	}
	return written(to, ".")
}

func copyEntry(from, to *os.Root, name string, written Written) error {
	file, dir, info, err := openEntry(from, name)
	switch {
	case err != nil:
		return fmt.Errorf("open %s: %w", filepath.Join(from.Name(), name), err)
	case dir != nil:
		defer func() { _ = dir.Close() }()
		target, err := makeDir(to, name, info.Mode().Perm()|0o700)
		if err != nil {
			return fmt.Errorf("make %s: %w", filepath.Join(to.Name(), name), err)
		}
		defer func() { _ = target.Close() }()
		return copyTree(dir, target, written)
	case file != nil:
		defer func() { _ = file.Close() }()
		if err := writeFile(to, name, file, info.Mode()); err != nil {
			return fmt.Errorf("write %s: %w", filepath.Join(to.Name(), name), err)
		}
		return written(to, name)
	}
	return nil
}

// openAttempts bounds how often openEntry looks again at a name whose entry
// was replaced between the look and the opening, as a program that saves a
// file does by renaming a new one over it.
const openAttempts = 100

// openEntry opens the regular file or the directory name of dir. It returns
// neither when name is gone or is something else.
func openEntry(dir *os.Root, name string) (*os.File, *os.Root, os.FileInfo, error) {
	var last error
	for range openAttempts {
		seen, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, nil
		}
		if err != nil {
			return nil, nil, nil, err
		}
		beforeCopy(filepath.Join(dir.Name(), name))
		switch {
		case seen.IsDir():
			var sub *os.Root
			if sub, last = openSeenDir(dir, name, seen); last == nil {
				return nil, sub, seen, nil
			}
		case seen.Mode().IsRegular():
			var f *os.File
			if f, last = openSeenFile(dir, name, seen); last == nil {
				return f, nil, seen, nil
			}
		default:
			return nil, nil, nil, nil
		}
	}
	return nil, nil, nil, last
}

var errReplaced = errors.New("it was replaced while it was opened")

func openSeenDir(dir *os.Root, name string, seen os.FileInfo) (*os.Root, error) {
	sub, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if info, err := sub.Stat("."); err != nil || !os.SameFile(seen, info) {
		_ = sub.Close()
		return nil, errors.Join(errReplaced, err)
	}
	return sub, nil
}

func openSeenFile(dir *os.Root, name string, seen os.FileInfo) (*os.File, error) {
	// Without O_NONBLOCK a pipe put in the file's place would hold the open.
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !os.SameFile(seen, info) {
		_ = f.Close()
		return nil, errors.Join(errReplaced, err)
	}
	return f, nil
}

// makeDir opens the directory name of dir. It makes the directory when there
// is none, also in the place of a link or a file.
func makeDir(dir *os.Root, name string, mode os.FileMode) (*os.Root, error) {
	seen, err := dir.Lstat(name)
	if err == nil && !seen.IsDir() {
		if err := dir.Remove(name); err != nil {
			return nil, err
		}
		err = fs.ErrNotExist
	}
	if errors.Is(err, fs.ErrNotExist) {
		if err := dir.Mkdir(name, mode); err != nil {
			return nil, err
		}
		seen, err = dir.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	return openSeenDir(dir, name, seen)
}

// CreatePrivate creates path as a new file that only this process's user can
// read. What stands at path is replaced, never opened: a file there keeps its
// owner, who could read what is written to it, and a link leads elsewhere
// (GitHub #1726). A folder or a device there is an error.
func CreatePrivate(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && (info.Mode().IsRegular() || info.Mode()&fs.ModeSymlink != 0) {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- the caller names its own output
}

// TarGzDir packages dir's contents (not dir itself) into a gzip tarball at
// out, a new file made by CreatePrivate. Only regular files and directories are
// emitted; symlinks and other special entries are skipped so the archive can't
// carry a link that a later extraction would follow. The archive's last bytes
// are written when it is closed, so nil means that they are on the disk too;
// after an error the file at out is not an archive.
func TarGzDir(dir, out string) error {
	f, err := CreatePrivate(out)
	if err != nil {
		return err
	}
	return writeTarGz(dir, f)
}

// writeTarGz writes dir's archive to f and closes it.
func writeTarGz(dir string, f *os.File) (err error) {
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	defer func() { err = errors.Join(err, tw.Close(), gz.Close(), f.Close()) }()

	return filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if rel == "." {
			return nil
		}
		// Skip symlinks / sockets / devices: only ship regular
		// files + dirs. tar.FileInfoHeader on a symlink would emit a
		// TypeSymlink the extractor drops anyway; skipping here keeps
		// the archive contents honest.
		if !info.Mode().IsRegular() && !info.IsDir() {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = rel
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			in, err := os.Open(path)
			if err != nil {
				return err
			}
			defer func() { _ = in.Close() }()
			if _, err := io.Copy(tw, in); err != nil {
				return err
			}
		}
		return nil
	})
}

// UntarGz extracts a tar.gz archive into dir. It rejects absolute
// paths and any entry whose joined target escapes the extraction root
// (Zip-Slip), and silently drops symlink / hardlink entries so a
// crafted archive can't redirect a later file write outside dir.
func UntarGz(archive, dir string) error {
	return UntarGzWithLimits(archive, dir, ExtractLimits{
		MaxEntries: defaultMaxExtractEntries,
		MaxBytes:   defaultMaxExtractBytes,
	})
}

// UntarGzWithLimits extracts a tar.gz archive without following links already
// present below dir and rejects archives above the supplied expanded limits.
func UntarGzWithLimits(archive, dir string, limits ExtractLimits) error {
	if limits.MaxEntries <= 0 || limits.MaxBytes <= 0 {
		return errors.New("archive extraction limits must be positive")
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	var entries int
	var expandedBytes int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		entries++
		if entries > limits.MaxEntries {
			return fmt.Errorf("archive exceeds %d entry limit", limits.MaxEntries)
		}
		written, err := extractEntry(tr, hdr, dir, limits.MaxBytes-expandedBytes)
		if err != nil {
			return err
		}
		expandedBytes += written
	}
}

func extractEntry(tr io.Reader, hdr *tar.Header, dir string, remainingBytes int64) (int64, error) {
	target, err := safepath.JoinUnderRel(dir, hdr.Name)
	if err != nil {
		return 0, fmt.Errorf("refusing entry with unsafe path %q: %w", hdr.Name, err)
	}
	mode := os.FileMode(hdr.Mode) & 0o777
	switch hdr.Typeflag {
	case tar.TypeDir:
		return 0, os.MkdirAll(target, mode)
	case tar.TypeReg:
		if hdr.Size < 0 || hdr.Size > remainingBytes {
			return 0, fmt.Errorf("archive exceeds expanded-byte limit")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return 0, err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return 0, err
		}
		if _, err := io.CopyN(out, tr, hdr.Size); err != nil {
			_ = out.Close()
			return 0, err
		}
		return hdr.Size, out.Close()
	default:
		return 0, nil
	}
}

// FileSize returns the size of p in bytes, or 0 if it can't be
// stat'd.
func FileSize(p string) int64 {
	if info, err := os.Stat(p); err == nil {
		return info.Size()
	}
	return 0
}
