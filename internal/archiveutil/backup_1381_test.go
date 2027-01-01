package archiveutil

// GitHub #1381, journey 4 (backup and restore). Found at: review, where an
// operator would observe each of them (e2e-lane): test/e2e/journeys
// TestBackupAndRestoreRefused covers the full disk and the socket there. The
// tests here fix the moments that a real disk or daemon gives only by chance.

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The last bytes of an archive are written when it is closed. On a disk that
// is full by then, TarGzDir reported success for an archive without its end.
func TestTarGzDir1381_ReportsAFullDiskAtTheEnd(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("this system has no /dev/full")
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "small.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTarGz(src, full); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("an archive onto a full disk: %v, want ENOSPC", err)
	}
}

// A running daemon removes task folders while a backup copies them.
func TestCopyDir1381_AFileThatGoesAwayIsNoError(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	for _, name := range []string{"a", "b/c", "d"} {
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The walk has read the folder's names when it visits "a".
	beforeCopy = func(path string) {
		switch filepath.Base(path) {
		case "a":
			_ = os.RemoveAll(filepath.Join(src, "b"))
		case "d":
			_ = os.Remove(path)
		}
	}
	defer func() { beforeCopy = func(string) {} }()
	if err := CopyDir(src, dst, nil); err != nil {
		t.Fatalf("CopyDir: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "a")); err != nil || string(b) != "a" {
		t.Errorf("a = %q, %v", b, err)
	}
	if err := CopyDir(filepath.Join(src, "absent"), dst, nil); !os.IsNotExist(err) {
		t.Errorf("a missing source folder: %v, want not-exist", err)
	}
}

// A folder without the right to write, as Go's module cache has them, and a
// socket, as git's file system monitor keeps in .git.
func TestCopyDir1381_ReadOnlyFoldersAndSockets(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	ro := filepath.Join(src, "module")
	if err := os.Mkdir(ro, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "go.mod"), []byte("module x"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o500); err != nil { //nolint:gosec // the case under test
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(ro, 0o700) }() //nolint:gosec // so that the test's folder can go
	t.Chdir(src)
	l, err := net.Listen("unix", "monitor.ipc")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if err := CopyDir(src, dst, nil); err != nil {
		t.Fatalf("CopyDir: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "module", "go.mod")); err != nil || string(b) != "module x" {
		t.Errorf("module/go.mod = %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "monitor.ipc")); !os.IsNotExist(err) {
		t.Errorf("the socket was copied: %v", err)
	}
}
