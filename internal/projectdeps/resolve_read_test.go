package projectdeps

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Review of GitHub #81, 2026-12-24: agents write the checkout, and the daemon
// reads these files before every step. A sparse go.sum of 1 GiB cost it 2 GB
// of memory; one of 40 GB would have ended it.
func TestReadProjectFile_RefusesAnOversizedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "go.sum")
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	require.NoError(t, os.Truncate(path, maxProjectFileBytes+1))
	_, err := readProjectFile(dir, path)
	require.ErrorContains(t, err, "larger than")

	require.NoError(t, os.Truncate(path, maxProjectFileBytes))
	got, err := readProjectFile(dir, path)
	require.NoError(t, err)
	require.Len(t, got, maxProjectFileBytes)
}

// A named pipe with no writer must not block the daemon: the open itself does
// not wait, so there is no moment between a check and the open to swap one in.
func TestReadProjectFile_DoesNotWaitOnAPipe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "go.sum")
	require.NoError(t, syscall.Mkfifo(path, 0o644))
	done := make(chan error, 1)
	go func() { _, err := readProjectFile(dir, path); done <- err }()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("the read waits on a pipe")
	}
}
