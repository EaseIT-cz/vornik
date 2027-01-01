package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1563: a new database was 0644 in a 0755 folder, so every account of
// the machine could read the tasks and chats in it.
func TestConnect1563_ANewDatabaseIsTheOwners(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "vornik.db")
	db, err := Connect(context.Background(), FixtureConfig(path))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE mode_1563 (x INTEGER)`) // the write-ahead log exists now
	require.NoError(t, err)
	mode := func(p string) os.FileMode {
		info, err := os.Stat(p)
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	require.Zero(t, mode(filepath.Dir(path))&0o007, "the folder")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		require.Zero(t, mode(path+suffix)&0o077, "vornik.db%s", suffix)
	}
}

// What its owner has shared stays shared.
func TestConnect1563_AnExistingFileKeepsItsMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vornik.db")
	require.NoError(t, os.WriteFile(path, nil, 0o640))
	require.NoError(t, os.Chmod(path, 0o640))
	db, err := Connect(context.Background(), FixtureConfig(path))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o640), info.Mode().Perm())
}
