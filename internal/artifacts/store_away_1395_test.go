package artifacts

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// awayOnce loses the connection of its first Create, before or after the row
// is written.
type awayOnce struct {
	*MockArtifactRepo
	then         func() // called when the connection is lost
	landed, done bool
}

func (r *awayOnce) Create(ctx context.Context, a *persistence.Artifact) error {
	if !r.done {
		r.done = true
		if r.landed {
			_ = r.MockArtifactRepo.Create(ctx, a)
		}
		if r.then != nil {
			r.then()
		}
		return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	if r.artifacts[a.ID] != nil {
		return persistence.ErrDuplicateKey
	}
	return r.MockArtifactRepo.Create(ctx, a)
}

// PostgreSQL restarts as a step ends. The step is not run again (GitHub #1395),
// so the file it made must be kept now. Found by review; a user would see it at
// e2e-lane.
func TestStoreFile1395_AFileIsKeptWhenTheDatabaseIsAway(t *testing.T) {
	for name, landed := range map[string]bool{"not written": false, "answer lost": true} {
		t.Run(name, func(t *testing.T) {
			repo := &awayOnce{MockArtifactRepo: NewMockArtifactRepo(), landed: landed}
			s, err := New(WithBasePath(t.TempDir()), WithRepository(repo))
			require.NoError(t, err)
			path := filepath.Join(t.TempDir(), "report.md")
			require.NoError(t, os.WriteFile(path, []byte("the report"), 0o600))
			stored, err := s.Store(context.Background(), "p", "x", "t", "report.md", path)
			require.NoError(t, err)
			assert.Len(t, repo.artifacts, 1)
			assert.FileExists(t, stored.StoragePath)
		})
	}
}

// noDeletes counts the files the store takes back.
type noDeletes struct {
	FileBackend
	deleted int
}

func (b *noDeletes) Delete(context.Context, string) error { b.deleted++; return nil }

// The database does not come back in time. The row may have been written, so
// the file it names stays.
func TestStoreFile1395_TheFileStaysWhenTheAnswerIsLost(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	repo := &awayOnce{MockArtifactRepo: NewMockArtifactRepo(), landed: true, then: cancel} // ends the wait
	local, err := NewLocalBackend(t.TempDir())
	require.NoError(t, err)
	files := &noDeletes{FileBackend: local}
	s, err := New(WithBackend(files), WithRepository(repo))
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "report.md")
	require.NoError(t, os.WriteFile(path, []byte("the report"), 0o600))
	_, err = s.Store(ctx, "p", "x", "t", "report.md", path)
	require.Error(t, err)
	require.Len(t, repo.artifacts, 1)
	assert.Zero(t, files.deleted)
}
