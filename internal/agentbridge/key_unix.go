//go:build unix

package agentbridge

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// LoadKey reads a namespace's key file. It must be a regular file the
// caller owns, readable by no one else.
func LoadKey(path string) (string, error) {
	// Review 6f6b F11: a symlink is refused, and the checks run on the
	// opened descriptor, so a swap between check and read cannot redirect
	// the bridge to another file.
	if li, err := os.Lstat(path); errors.Is(err, fs.ErrPermission) {
		// The directory belongs to someone else (a harness run as a
		// service user): reconnecting would not help (DoD lane bring-up,
		// 2026-10-02).
		return "", fmt.Errorf("cannot reach %s: permission denied; run vornikctl agent connect as the user the harness runs as", path)
	} else if err != nil {
		return "", fmt.Errorf("no key at %s; run vornikctl agent connect first", path)
	} else if li.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symlink; run vornikctl agent connect again", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrPermission) {
		return "", fmt.Errorf("cannot read %s: permission denied; run vornikctl agent connect as the user the harness runs as", path)
	}
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s must be a file readable by you only (chmod 600)", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != currentUID() {
		// Plan P6 amendment F9: a harness run as a service user.
		return "", fmt.Errorf("%s belongs to another user; run vornikctl agent connect as the user the harness runs as", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	k := strings.TrimSpace(string(b))
	if k == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return k, nil
}
