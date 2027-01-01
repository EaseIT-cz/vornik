package projectarchive

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/registry"
)

// Found by reading for GitHub #1494, 2026-12-26: a project's id stands inside its
// file, and the file can have any name. Archiving and deleting went by the name:
// with the project "b" in a.yaml, archiving "a" archived b, and b's data went after
// seven days.
func TestProjectFile1494_AnotherProjectsFileIsNotTouched(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"its name holds another project":  {"a.yaml": "projectId: b\n", "old-a.yaml": "projectId: a\n"},
		"it is in a file of another name": {"old-a.yml": "projectId: a\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o755); err != nil {
				t.Fatal(err)
			}
			for f, body := range files {
				if err := os.WriteFile(filepath.Join(dir, "projects", f), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			patched := false
			svc := &LifecycleService{ConfigDir: dir, Patcher: func(b []byte, _ []PatchOp) ([]byte, error) { patched = true; return b, nil }}
			if _, err := svc.Archive(context.Background(), "a", ArchiveInput{}); err == nil || patched {
				t.Errorf("archive: err = %v, file changed = %v", err, patched)
			}

			db, wiper := &stubDeleter{}, &stubWiper{}
			sw := NewSweeper(Config{DataDeleter: db, ConfigDir: dir, ArtifactWiper: wiper, Logger: zerolog.Nop(),
				Registry: newTestRegistry(map[string]*registry.Project{"a": {ID: "a", Lifecycle: registry.ProjectLifecycle{Status: "archived",
					ScheduledDeleteAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}}})})
			sw.sweepOnce(context.Background())
			if o, _ := sw.LastOutcome("a"); o.Err == nil || !strings.Contains(o.Err.Error(), "a.y") {
				t.Errorf("outcome = %v, want a refusal that names the file", o.Err)
			}
			if len(db.called)+len(wiper.calls) > 0 {
				t.Error("data was deleted although the project's file is not its own")
			}
			for f := range files {
				if _, err := os.Stat(filepath.Join(dir, "projects", f)); err != nil {
					t.Errorf("%s: %v", f, err)
				}
			}
		})
	}
}

// GitHub #1494: a project whose deletion date cannot be read never becomes due,
// and nothing said so.
func TestSweeper1494_NamesAnUnreadableDeletionDate(t *testing.T) {
	var log bytes.Buffer
	sw := NewSweeper(Config{Logger: zerolog.New(&log), DataDeleter: &stubDeleter{}, Registry: newTestRegistry(map[string]*registry.Project{
		"a": {ID: "a", Lifecycle: registry.ProjectLifecycle{Status: "archived", ScheduledDeleteAt: "31.1.2027"}},
		"b": {ID: "b", Lifecycle: registry.ProjectLifecycle{Status: "archived"}}, // archived for good
	})})
	sw.sweepOnce(context.Background())
	if got := log.String(); strings.Count(got, "never deleted") != 1 || !strings.Contains(got, "31.1.2027") {
		t.Errorf("log: %s", got)
	}
}

// GitHub #1494: a message still being answered during the deletion stored its chat
// and its audit row afterwards, and nothing deleted them.
func TestSweeper1494_DeletesRowsThatComeAfterTheDeletion(t *testing.T) {
	for name, again := range map[string]bool{"the project is gone": false, "created again under the same name": true} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			gone := &registry.Project{ID: "a", Lifecycle: registry.ProjectLifecycle{Status: "archived", ScheduledDeleteAt: "2027-01-01T00:00:00Z"}}
			reg := newTestRegistry(map[string]*registry.Project{"a": gone})
			db := &stubDeleter{}
			sw := NewSweeper(Config{Logger: zerolog.Nop(), DataDeleter: db, Registry: reg, Clock: func() time.Time { return now },
				Reload: func(context.Context) error {
					registry.SeedForTest(reg, map[string]*registry.Project{})
					return nil
				}})
			sw.sweepOnce(context.Background())
			now = now.Add(10 * time.Minute) // another project's delete-now
			sw.sweepOnce(context.Background())
			if len(db.called) != 1 {
				t.Fatalf("deletions after ten minutes: %v, want the first alone", db.called)
			}
			want := 2
			if again {
				registry.SeedForTest(reg, map[string]*registry.Project{"a": {ID: "a"}})
				want = 1
			}
			for range 2 {
				now = now.Add(time.Hour)
				sw.sweepOnce(context.Background())
			}
			if len(db.called) != want {
				t.Errorf("deletions: %v, want %d", db.called, want)
			}
		})
	}
}

// GitHub #1594: the project was created again in a file of another name and is
// not loaded yet, for example because the reload failed.
func TestSweeper1594_ProjectInAFileOfAnotherNameKeepsItsRows(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	sw := NewSweeper(Config{Logger: zerolog.Nop(), ConfigDir: dir})
	if sw.hasProjectFile("a") {
		t.Error("no file, but the project is taken as created again")
	}
	if err := os.WriteFile(filepath.Join(dir, "projects", "new.yaml"), []byte("projectId: a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !sw.hasProjectFile("a") {
		t.Error("the project's file was not found: its rows would be deleted")
	}
}
