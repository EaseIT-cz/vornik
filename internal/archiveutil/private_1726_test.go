//go:build unix

package archiveutil

// GitHub #1726: an archive of the database or of keys was written with the
// umask's mode, or into a file that another local user had put at its name.
// Found at: review. The callers' tests are in internal/cli.

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTarGzDir1726_TheArchiveIsAPrivateNewFile(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	src, dir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "a"), []byte("a"), 0o600))
	theirs := filepath.Join(dir, "theirs")
	for name, plant := range map[string]func(out string) error{
		"nothing there":  func(string) error { return nil },
		"an open file":   func(out string) error { return os.WriteFile(out, []byte("planted"), 0o666) },
		"a link":         func(out string) error { return os.Symlink(theirs, out) },
		"a file to read": func(out string) error { return os.Link(theirs, out) },
	} {
		require.NoError(t, os.WriteFile(theirs, []byte("before"), 0o666)) //nolint:gosec // the planted file
		out := filepath.Join(t.TempDir(), "out.tgz")
		require.NoError(t, plant(out), name)
		held, _ := os.Open(out) // a reader from before the archive
		require.NoError(t, TarGzDir(src, out), name)

		info, err := os.Lstat(out)
		require.NoError(t, err, name)
		require.Equal(t, os.FileMode(0o600), info.Mode(), name)
		if held != nil {
			before, err := held.Stat()
			require.NoError(t, err, name)
			require.False(t, os.SameFile(before, info), "%s: the archive is in the file that was there", name)
			_ = held.Close()
		}
		b, err := os.ReadFile(theirs)
		require.NoError(t, err, name)
		require.Equal(t, "before", string(b), "%s: written through", name)
	}
}

func TestCreatePrivate1726_RefusesWhatIsNoFile(t *testing.T) {
	dir := t.TempDir()
	_, err := CreatePrivate(dir)
	require.ErrorIs(t, err, os.ErrExist)
	require.DirExists(t, dir)
}
