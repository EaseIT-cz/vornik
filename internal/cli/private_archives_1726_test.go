//go:build unix

package cli

// GitHub #1726: a support bundle, also one with keys in it, was readable by
// every local user, and a backup went into a <name>.partial that somebody else
// had made. Found at: review. Regression test at: integration (the commands'
// own writers, on real files; the other user is this one, because no test has
// two).

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
)

func TestSupportBundle1726_OnlyItsWriterReadsIt(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	for _, raw := range []bool{false, true} {
		dir := t.TempDir()
		bundle, final := filepath.Join(dir, "b"), filepath.Join(dir, "out.tar.gz")
		require.NoError(t, os.Mkdir(bundle, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(bundle, "x"), []byte("sk-key"), 0o600))
		theirs := filepath.Join(dir, "theirs")
		require.NoError(t, os.WriteFile(theirs, nil, 0o600))
		require.NoError(t, os.Symlink(theirs, final+".tmp")) // the name is predictable to the second
		require.NoError(t, rewriteManifestAndTar(bundle, final, nil, map[string]int{}, supportReportOptions{IncludeRaw: raw}, collectionProvenance{Path: "daemon"}))
		info, err := os.Lstat(final)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode(), "raw=%v", raw)
		b, err := os.ReadFile(theirs)
		require.NoError(t, err)
		require.Empty(t, b, "raw=%v: written through the planted link", raw)
	}
}

func TestBackup1726_TheArchiveIsNotWrittenIntoAPlantedFile(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "pg_dump"),
		[]byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -f ] && echo dump > \"$2\"; shift; done\n"), 0o755)) //nolint:gosec // a program
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	out := filepath.Join(dir, "backup.tgz")
	require.NoError(t, os.WriteFile(out+".partial", []byte("planted"), 0o666)) //nolint:gosec // the planted file
	held, err := os.Open(out + ".partial")
	require.NoError(t, err)
	defer func() { _ = held.Close() }()

	require.NoError(t, writeBackupArchive(&config.Config{Database: config.DatabaseConfig{Driver: "postgres", Name: "x"}}, "", out, "", false, false))

	info, err := os.Lstat(out)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	before, err := held.Stat()
	require.NoError(t, err)
	require.False(t, os.SameFile(before, info), "the archive is in the file that was there")
}
