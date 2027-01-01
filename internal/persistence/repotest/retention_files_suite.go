package repotest

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/artifacts/s3"
	"vornik.io/vornik/internal/artifacts/s3/s3test"
	"vornik.io/vornik/internal/retention"
)

// runRetentionFiles pins GitHub #1423 (found at review, 2026-12-25) on a real
// database and the real S3 backend over an in-memory server: retention deleted
// the row and left the object, and the artifacts of a deleted task or execution
// lost their rows to the cascade while their files stayed.
func runRetentionFiles(t *testing.T, f *cascadeFixture) {
	ctx := context.Background()
	store, server, src := s3FileStore(t, f)
	put := func(task, exec string) string {
		t.Helper()
		a, err := store.Store(ctx, f.project, exec, task, f.id("file")+".txt", src)
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	old := f.seedTime(f.now.AddDate(0, 0, -100))
	ended := func(task string, at any) string {
		t.Helper()
		id := f.newExec(task)
		f.must(`UPDATE executions SET status = 'COMPLETED', created_at = $1 WHERE id = $2`, at, id)
		return id
	}

	live := f.newTask(nil)
	recent := f.seedTime(f.now.AddDate(0, 0, -1))
	keptExec, oldExec := ended(live, recent), ended(live, old)
	oldTask := f.newTaskAt(nil, f.now.AddDate(0, 0, -100))
	taskExec := ended(oldTask, recent)

	kept, aged := put(live, keptExec), put(live, keptExec)
	f.must(`UPDATE artifacts SET created_at = $1 WHERE id = $2`, old, aged)
	young1, young2 := put(live, oldExec), put(oldTask, taskExec) // go with their parents
	f.must(`UPDATE artifacts SET created_at = $1 WHERE id IN ($2, $3, $4)`, recent, kept, young1, young2)

	policy := filesPolicy(f.project)
	sw := retention.New(f.db, zerolog.Nop(), retention.WithFiles(store),
		retention.WithClock(func() time.Time { return f.now }))
	expect := func(step string, rows map[string]map[string]int, objects int) {
		t.Helper()
		for table, ids := range rows {
			for id, want := range ids {
				if n := f.count(table, "id", id); n != want {
					t.Errorf("%s: %s %s: %d row(s), want %d", step, table, id, n, want)
				}
			}
		}
		if len(server.Objects) != objects {
			t.Errorf("%s: %d objects, want %d", step, len(server.Objects), objects)
		}
	}
	all := map[string]map[string]int{
		"artifacts":  {kept: 1, aged: 1, young1: 1, young2: 1},
		"executions": {keptExec: 1, oldExec: 1, taskExec: 1}, "tasks": {live: 1, oldTask: 1}}

	c, err := sw.Preview(ctx, policy)
	if err != nil || c.Artifacts != 3 || c.ArtifactFiles != 3 || c.ArtifactFilesUncounted || c.Tasks != 1 {
		t.Errorf("Preview = %d artifacts, %d files, uncounted %v, %d tasks, %v; want 3, 3, false, 1", c.Artifacts, c.ArtifactFiles, c.ArtifactFilesUncounted, c.Tasks, err)
	}
	server.ListErr = errors.New("503")
	if c, err = sw.Preview(ctx, policy); err != nil || c.Artifacts != 3 || !c.ArtifactFilesUncounted {
		t.Errorf("Preview without the server = %d artifacts, uncounted %v, %v; want 3, true", c.Artifacts, c.ArtifactFilesUncounted, err)
	}
	server.ListErr = nil

	// The server refuses: no row goes that names a file, nor its parents.
	server.DeleteErr = errors.New("503")
	if c, err = sw.Sweep(ctx, policy); err != nil || c.ArtifactFilesFailed != 3 || c.Artifacts+c.ArtifactFiles+c.Tasks+c.Executions != 0 {
		t.Errorf("Sweep while the server refuses: %+v, %v; want 3 failed and nothing deleted", c, err)
	}
	expect("server refuses", all, 4)

	// The next run finishes.
	server.DeleteErr = nil
	if c, err = sw.Sweep(ctx, policy); err != nil || c.ArtifactFilesFailed != 0 || c.Artifacts != 3 || c.ArtifactFiles != 3 || c.Tasks != 1 {
		t.Errorf("Sweep: %+v, %v; want 3 artifacts, 3 files, 1 task", c, err)
	}
	expect("next run", map[string]map[string]int{
		"artifacts":  {kept: 1, aged: 0, young1: 0, young2: 0},
		"executions": {keptExec: 1, oldExec: 0, taskExec: 0}, "tasks": {live: 1, oldTask: 0}}, 1)
	if a, err := f.repos.Artifacts.Get(ctx, kept); err != nil || a == nil {
		t.Errorf("the kept artifact: %v", err)
	} else if _, err := store.Retrieve(ctx, a.ID); err != nil {
		t.Errorf("the kept file: %v", err)
	}
}

// runRetentionSharedFile pins the review find on 9d6e1a6df (2026-12-26): two
// rows of one execution can name one path, because a step wrote the same output
// name twice (108 rows on 52 paths in one production database). The older row
// was due and took the file, with the newer row's content.
func runRetentionSharedFile(t *testing.T, f *cascadeFixture) {
	ctx := context.Background()
	store, server, src := s3FileStore(t, f)
	task := f.newTask(nil)
	exec := f.newExec(task)
	put := func() string {
		t.Helper()
		a, err := store.Store(ctx, f.project, exec, task, "result.txt", src)
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	older := put()
	if err := os.WriteFile(src, []byte("the newer content"), 0o600); err != nil {
		t.Fatal(err)
	}
	newer := put()
	old, recent := f.seedTime(f.now.AddDate(0, 0, -100)), f.seedTime(f.now.AddDate(0, 0, -1))
	f.must(`UPDATE artifacts SET created_at = $1 WHERE id = $2`, old, older)
	f.must(`UPDATE artifacts SET created_at = $1 WHERE id = $2`, recent, newer)
	if len(server.Objects) != 1 {
		t.Fatalf("%d objects, want 1: the two rows must share a path", len(server.Objects))
	}
	sw := retention.New(f.db, zerolog.Nop(), retention.WithFiles(store),
		retention.WithClock(func() time.Time { return f.now }))
	policy := filesPolicy(f.project)

	if c, err := sw.Preview(ctx, policy); err != nil || c.Artifacts != 1 || c.ArtifactFiles != 0 {
		t.Errorf("Preview = %d artifacts, %d files, %v; want 1, 0", c.Artifacts, c.ArtifactFiles, err)
	}
	if c, err := sw.Sweep(ctx, policy); err != nil || c.Artifacts != 1 || c.ArtifactFiles != 0 || c.ArtifactFilesFailed != 0 {
		t.Errorf("Sweep = %+v, %v; want the older row alone", c, err)
	}
	if f.count("artifacts", "id", older) != 0 || f.count("artifacts", "id", newer) != 1 {
		t.Error("want the older row gone and the newer kept")
	}
	if _, err := store.Retrieve(ctx, newer); err != nil {
		t.Errorf("the newer row lost its file: %v", err)
	}

	// When both rows are due, they and the one file go.
	older = put()
	f.must(`UPDATE artifacts SET created_at = $1 WHERE id IN ($2, $3)`, old, older, newer)
	if c, err := sw.Preview(ctx, policy); err != nil || c.Artifacts != 2 || c.ArtifactFiles != 1 {
		t.Errorf("Preview, both due = %d artifacts, %d files, %v; want 2, 1", c.Artifacts, c.ArtifactFiles, err)
	}
	if c, err := sw.Sweep(ctx, policy); err != nil || c.Artifacts != 2 || c.ArtifactFiles != 1 || len(server.Objects) != 0 {
		t.Errorf("Sweep, both due = %+v, %v, %d objects; want 2 rows, 1 file, 0 objects", c, err, len(server.Objects))
	}
}

// runRetentionOutsideFile pins the second find of that review: a row whose file
// is outside the store's folders stays for ever, so the log must name its path,
// also when another file failed first.
func runRetentionOutsideFile(t *testing.T, f *cascadeFixture) {
	ctx := context.Background()
	store, server, src := s3FileStore(t, f) // src is outside the store's folder
	task := f.newTask(nil)
	exec := f.newExec(task)
	var ids []string
	for i := 0; i < 2; i++ {
		a, err := store.Store(ctx, f.project, exec, task, f.id("file")+".txt", src)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.ID)
	}
	old := f.seedTime(f.now.AddDate(0, 0, -100))
	f.must(`UPDATE artifacts SET created_at = $1 WHERE id = $2`, old, ids[0])
	f.must(`UPDATE artifacts SET created_at = $1, storage_path = $2 WHERE id = $3`, old, src, ids[1])
	server.DeleteErr = errors.New("503")

	var log bytes.Buffer
	sw := retention.New(f.db, zerolog.New(&log), retention.WithFiles(store),
		retention.WithClock(func() time.Time { return f.now }))
	c, err := sw.Sweep(ctx, filesPolicy(f.project))
	if err != nil || c.ArtifactFilesFailed != 2 || f.count("artifacts", "id", ids[1]) != 1 {
		t.Errorf("Sweep = %+v, %v; want both rows kept and counted", c, err)
	}
	if !strings.Contains(log.String(), `"outside_path":"`+src+`"`) {
		t.Errorf("the log does not name the path outside the store: %s", log.String())
	}
	if _, err := os.Stat(src); err != nil {
		t.Errorf("the file outside the store: %v", err)
	}
}

// s3FileStore returns a store on an in-memory S3 server, and a file to put there.
func s3FileStore(t *testing.T, f *cascadeFixture) (*artifacts.Store, *s3test.Client, string) {
	t.Helper()
	base := t.TempDir()
	server := s3test.NewClient()
	store, err := artifacts.New(artifacts.WithBasePath(base), artifacts.WithRepository(f.repos.Artifacts),
		artifacts.WithBackend(s3.NewWithClient(s3.Options{Region: "r", Bucket: "b"}, server)))
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(src, []byte("personal data"), 0o600); err != nil {
		t.Fatal(err)
	}
	return store, server, src
}

// filesPolicy makes tasks, executions and artifacts due after 60 days and
// nothing else.
func filesPolicy(project string) retention.Policy {
	const far = 3650
	return retention.Policy{ProjectID: project, TasksDays: 60, ExecutionsDays: 60, ArtifactsDays: 60,
		TaskLLMUsageDays: far, ToolAuditDays: far, TaskMessagesDays: far, MemoryIngestAuditDays: far,
		MemoryPolicyEvalAllowDays: far, MemoryPolicyEvalBlockDays: far, MemoryEvictionAuditDays: far, ChatAuditDays: far}
}

// must runs a statement that prepares the fixture.
func (f *cascadeFixture) must(q string, args ...any) {
	f.t.Helper()
	if err := f.exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}
