package safepath

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// OpenRegular opens rel beneath root, a folder that an agent can write
// (GitHub #359, 15-artifact-store.md §13.3 H1). os.Root resolves every
// component relative to the previous component's descriptor with O_NOFOLLOW,
// follows a symlink only when it is relative and stays beneath root, and
// refuses an absolute or escaping one; so a component swapped for a symlink
// after a listing through the same root either still lands beneath root or the
// open fails. O_NONBLOCK keeps a FIFO from blocking the open; the Fstat on the
// opened descriptor must report a regular file. Every later decision about the
// file reads this descriptor, never the path again.
func OpenRegular(root *os.Root, rel string) (*os.File, os.FileInfo, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s: not a regular file (%s)", rel, info.Mode().Type())
	}
	return f, info, nil
}

// ReadFileIn reads rel beneath dir, a folder that an agent can write, by
// OpenRegular's rule: a regular file that lies in dir, whatever the agent left
// under that name (GitHub #1591, #1594). A file over limit bytes is refused
// unless cut, which returns its first limit bytes.
func ReadFileIn(dir, rel string, limit int64, cut bool) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, info, err := OpenRegular(root, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if !cut && info.Size() > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", rel, limit)
	}
	return io.ReadAll(io.LimitReader(f, limit)) // one that grows meanwhile is cut
}
