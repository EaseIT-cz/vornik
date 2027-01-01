package artifacts_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/artifacts/s3"
	"vornik.io/vornik/internal/artifacts/s3/s3test"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// oneRow is a repository that holds the rows a test creates.
type oneRow struct {
	persistence.ArtifactRepository
	rows map[string]*persistence.Artifact
}

func (r *oneRow) Create(_ context.Context, a *persistence.Artifact) error {
	r.rows[a.ID] = a
	return nil
}
func (r *oneRow) Get(_ context.Context, id string) (*persistence.Artifact, error) {
	if a, ok := r.rows[id]; ok {
		return a, nil
	}
	return nil, persistence.ErrNotFound
}

func TestOneRow_MissContract(t *testing.T) {
	repotest.AssertMissRepo(t, "ArtifactRepository.Get", (&oneRow{}).Get)
}

func (r *oneRow) List(_ context.Context, f persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
	var out []*persistence.Artifact
	for _, a := range r.rows {
		if a.ProjectID == *f.ProjectID {
			out = append(out, a)
		}
	}
	if f.Offset >= len(out) {
		return nil, nil
	}
	return out[f.Offset:], nil
}

func write(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func s3Store(t *testing.T, base string, opts ...artifacts.StoreOption) (*artifacts.Store, *s3test.Client, *oneRow) {
	t.Helper()
	c, repo := s3test.NewClient(), &oneRow{rows: map[string]*persistence.Artifact{}}
	b := s3.NewWithClient(s3.Options{Region: "r", Bucket: "b", Prefix: "pre"}, c)
	s, err := artifacts.New(append([]artifacts.StoreOption{artifacts.WithBasePath(base), artifacts.WithRepository(repo), artifacts.WithBackend(b)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s, c, repo
}

// GitHub #1423 (found at review): on S3 a row's storage_path names a local
// path where no file is. Whoever deleted by that path left the object.
func TestStoreFile1423_S3RemovesTheObjectAndTheLocalFile(t *testing.T) {
	ctx := context.Background()
	for name, link := range map[string]bool{"plain folder": false, "artifacts_path is a link": true} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			if link {
				l := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(base, l); err != nil {
					t.Fatal(err)
				}
				base = l
			}
			s, c, _ := s3Store(t, base)
			a, err := s.StoreInput(ctx, "p1", "a.txt", write(t, filepath.Join(t.TempDir(), "a.txt"), "body"))
			if err != nil {
				t.Fatal(err)
			}
			if exists(a.StoragePath) || len(c.Objects) != 1 {
				t.Fatalf("precondition: a file on S3 only; objects %v", c.Objects)
			}
			// Another project's id does not matter to the object: the row names it.
			if n, err := s.CountFiles(ctx, "p1", []string{a.StoragePath, "chat://inline", ""}); err != nil || n != 1 {
				t.Errorf("CountFiles = %d, %v; want 1", n, err)
			}
			c.DeleteErr = errors.New("503")
			if _, err := s.RemoveFile(ctx, "p1", a.StoragePath); err == nil {
				t.Error("a failed delete was reported as done")
			}
			c.DeleteErr = nil
			c.HeadErr = errors.New("503")
			if _, err := s.RemoveFile(ctx, "p1", a.StoragePath); err == nil {
				t.Error("an unreachable server was taken for a file that is gone")
			}
			c.HeadErr = nil
			if removed, err := s.RemoveFile(ctx, "p1", a.StoragePath); err != nil || !removed || len(c.Objects) != 0 {
				t.Fatalf("RemoveFile = %v, %v; objects left %v", removed, err, c.Objects)
			}
			if removed, err := s.RemoveFile(ctx, "p1", a.StoragePath); err != nil || removed {
				t.Errorf("second RemoveFile = %v, %v; want false, nil", removed, err)
			}
			// An attachment of an incoming mail, or a file from before S3.
			local := write(t, filepath.Join(base, "email-inbound", "p1", "m1", "b.txt"), "mail")
			if removed, err := s.RemoveFile(ctx, "p1", local); err != nil || !removed || exists(local) {
				t.Errorf("local file: RemoveFile = %v, %v; still there %v", removed, err, exists(local))
			}
		})
	}
}

func TestStoreFile1423_OutsideTheFoldersIsRefused(t *testing.T) {
	ctx := context.Background()
	base, mail := t.TempDir(), t.TempDir()
	dirs := artifacts.WithLocalDirs(func(p string) []string {
		if p == "p1" {
			return []string{mail}
		}
		return nil
	})
	onS3, _, _ := s3Store(t, base, dirs)
	local, err := artifacts.New(artifacts.WithBasePath(base), dirs)
	if err != nil {
		t.Fatal(err)
	}
	outside := write(t, filepath.Join(t.TempDir(), "x.txt"), "keep")
	escape := filepath.Join(base, "p1", "link")
	if err := os.MkdirAll(filepath.Dir(escape), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), escape); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*artifacts.Store{"s3": onS3, "local": local} {
		for _, p := range []string{outside, filepath.Join(escape, "x.txt"), filepath.Join(base, "..", filepath.Base(filepath.Dir(outside)), "x.txt")} {
			if _, err := s.RemoveFile(ctx, "p1", p); p != filepath.Join(base, "..", filepath.Base(filepath.Dir(outside)), "x.txt") && !errors.Is(err, artifacts.ErrOutsideStore) {
				t.Errorf("%s: RemoveFile(%s) err = %v, want ErrOutsideStore", name, p, err)
			}
			if err := s.CheckPath("p1", p); !errors.Is(err, artifacts.ErrOutsideStore) {
				t.Errorf("%s: CheckPath(%s) = %v, want ErrOutsideStore", name, p, err)
			}
			if _, err := s.OpenFile(ctx, "p1", p); !errors.Is(err, artifacts.ErrOutsideStore) {
				t.Errorf("%s: OpenFile(%s) err = %v, want ErrOutsideStore", name, p, err)
			}
		}
		if !exists(outside) {
			t.Fatalf("%s: a file outside the folders was deleted", name)
		}
		// The project's own attachment folder is allowed, another project's not.
		m := write(t, filepath.Join(mail, "m1", "a.txt"), "mail")
		if err := s.CheckPath("p2", m); !errors.Is(err, artifacts.ErrOutsideStore) {
			t.Errorf("%s: another project's attachment folder: %v", name, err)
		}
		if removed, err := s.RemoveFile(ctx, "p1", m); err != nil || !removed || exists(m) {
			t.Errorf("%s: attachment: %v, %v", name, removed, err)
		}
	}
	// Nothing is at the path: on local storage there is no file. On S3 the
	// object may exist under a key nobody can derive.
	gone := filepath.Join(t.TempDir(), "never.txt")
	if removed, err := local.RemoveFile(ctx, "p1", gone); err != nil || removed {
		t.Errorf("local, nothing there: %v, %v", removed, err)
	}
	if _, err := onS3.RemoveFile(ctx, "p1", gone); !errors.Is(err, artifacts.ErrOutsideStore) {
		t.Errorf("s3, nothing there: %v, want ErrOutsideStore", err)
	}
}

// GitHub #1424 (found at review): one reader for code that needs a path.
func TestStoreFile1424_LocalFileAndLocalOnlyRows(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	s, c, repo := s3Store(t, base)
	a, err := s.StoreInput(ctx, "p1", "a.txt", write(t, filepath.Join(t.TempDir(), "a.txt"), "body"))
	if err != nil {
		t.Fatal(err)
	}
	path, done, err := artifacts.LocalFile(ctx, s, "p1", a.StoragePath)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "body" || filepath.Base(path) != "a.txt" {
		t.Errorf("copy %s holds %q", path, b)
	}
	done()
	if exists(path) || exists(filepath.Dir(path)) {
		t.Error("the temporary copy stayed")
	}
	// A file on the disk is handed out as it is, also without a store.
	local := write(t, filepath.Join(base, "email-inbound", "p1", "m", "b.txt"), "mail")
	path, done, err = artifacts.LocalFile(ctx, nil, "p1", local)
	if err != nil || path != local {
		t.Errorf("LocalFile = %s, %v; want the path itself", path, err)
	}
	done()
	if !exists(local) {
		t.Error("the cleanup deleted the stored file")
	}
	if _, _, err := artifacts.LocalFile(ctx, nil, "p1", a.StoragePath); err == nil {
		t.Error("no store and no file: want an error")
	}
	// The attachments of incoming mails are local on every backend.
	repo.rows["m"] = &persistence.Artifact{ID: "m", ProjectID: "p1", StoragePath: local}
	if b, err := s.Retrieve(ctx, "m"); err != nil || string(b) != "mail" {
		t.Errorf("Retrieve(attachment) = %q, %v", b, err)
	}
	rc, err := s.Open(ctx, "m")
	if err != nil {
		t.Fatalf("Open(attachment): %v", err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "mail" {
		t.Errorf("Open(attachment) = %q", b)
	}
	// A server that does not answer is an error, not "no such file".
	c.GetErr = errors.New("503")
	if _, _, err := artifacts.LocalFile(ctx, s, "p1", a.StoragePath); err == nil || errors.Is(err, artifacts.ErrNotFound) {
		t.Errorf("unreachable server: %v", err)
	}
}

// GitHub #1423 (found at review): deleting a project left the attachments of
// its incoming e-mails, and on S3 the text extracted from its documents.
func TestDeleteProjectArtifacts1423_LocalTreesAndAttachments(t *testing.T) {
	ctx := context.Background()
	for name, onS3 := range map[string]bool{"s3": true, "local": false} {
		t.Run(name, func(t *testing.T) {
			base, mail := t.TempDir(), t.TempDir()
			dirs := artifacts.WithLocalDirs(func(string) []string { return []string{mail} })
			s, c, repo := s3Store(t, base, dirs)
			if !onS3 {
				var err error
				if s, err = artifacts.New(artifacts.WithBasePath(base), artifacts.WithRepository(repo), dirs); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.StoreInput(ctx, "p1", "a.txt", write(t, filepath.Join(t.TempDir(), "a.txt"), "body")); err != nil {
				t.Fatal(err)
			}
			gone := []string{
				write(t, filepath.Join(base, "p1", "extracted", "d1", "text.md"), "x"),
				write(t, filepath.Join(base, "email-inbound", "p1", "m1", "b.txt"), "x"),
			}
			custom := write(t, filepath.Join(mail, "m2", "c.txt"), "x")
			repo.rows["c"] = &persistence.Artifact{ID: "c", ProjectID: "p1", StoragePath: custom}
			kept := []string{
				write(t, filepath.Join(base, "p2", "e", "a.txt"), "x"),
				write(t, filepath.Join(base, "email-inbound", "p2", "m1", "b.txt"), "x"),
				write(t, filepath.Join(mail, "notes.txt"), "the operator's own file"),
			}
			// A link inside the tree is removed, never followed.
			if err := os.Symlink(filepath.Join(base, "p2"), filepath.Join(base, "p1", "other")); err != nil {
				t.Fatal(err)
			}
			if n, err := s.DeleteAttachmentFiles(ctx, "p1"); err != nil || n != 1 || exists(custom) {
				t.Errorf("DeleteAttachmentFiles = %d, %v; still there %v", n, err, exists(custom))
			}
			if n, err := s.DeleteProjectArtifacts(ctx, "p1"); err != nil || n < 3 {
				t.Errorf("DeleteProjectArtifacts = %d, %v; want at least 3", n, err)
			}
			if len(c.Objects) != 0 {
				t.Errorf("objects left: %v", c.Objects)
			}
			for _, p := range append(gone, filepath.Join(base, "p1"), filepath.Join(base, "email-inbound", "p1")) {
				if exists(p) {
					t.Errorf("%s is still there", p)
				}
			}
			for _, p := range kept {
				if !exists(p) {
					t.Errorf("%s was deleted", p)
				}
			}
		})
	}
}

// Found by reading for GitHub #1494, 2026-12-26: the deletion of a project called
// "email-inbound" took the attachments of every project, whose shared folder has
// that name.
func TestDeleteProjectArtifacts1494_TheSharedMailFolderIsNoProject(t *testing.T) {
	base := t.TempDir()
	s, err := artifacts.New(artifacts.WithBasePath(base))
	if err != nil {
		t.Fatal(err)
	}
	kept := write(t, filepath.Join(base, artifacts.EmailInboundDir, "p2", "m1", "b.txt"), "x")
	if _, err := s.DeleteProjectArtifacts(context.Background(), artifacts.EmailInboundDir); err == nil {
		t.Error("no error, although the project's own files were left")
	}
	if !exists(kept) {
		t.Error("another project's attachment is gone")
	}
}
