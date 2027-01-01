package missions

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/projectdeps"
)

// GitHub #1365, production, 2026-12-25: origin's default branch had a new
// go.sum, the mission's next task failed at its first step with "project
// dependencies are not installed", and the mission stood still until a person
// ran `vornikctl deps install`.

const lockLine = "pkg==1.0 --hash=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"

// needing is a forge world whose project declares dependencies that origin's
// branch names and nobody installed.
func needing(t *testing.T) *forgeWorld {
	w := newForgeWorld(t)
	seed := filepath.Join(t.TempDir(), "seed")
	git(t, t.TempDir(), "clone", "-q", w.remote, seed)
	write(t, seed, "requirements.lock", lockLine)
	git(t, seed, "add", "-A")
	git(t, seed, "commit", "-q", "-m", "a new dependency")
	git(t, seed, "push", "-q", "origin", "main")
	w.reg.GetProject(testProject).Dependencies = []projectdeps.Entry{{Ecosystem: projectdeps.EcosystemPip, Lockfile: "requirements.lock"}}
	return w
}

// install does what the command leaves behind: a complete tree with its marker.
func (w *forgeWorld) install() {
	w.t.Helper()
	key := projectdeps.CacheKey(projectdeps.EcosystemPip, []byte(lockLine), projectdeps.Platform())
	marker, err := projectdeps.EncodeMarker(projectdeps.MarkerMeta{Key: key, Images: []string{"localhost/coder:test", "localhost/plain:test"}})
	require.NoError(w.t, err)
	dir := filepath.Join(w.deps, key)
	require.NoError(w.t, os.MkdirAll(dir, 0o755))
	require.NoError(w.t, os.WriteFile(filepath.Join(dir, projectdeps.CompletionMarker), marker, 0o644))
}

func (w *forgeWorld) runs(task string) int {
	w.t.Helper()
	rows, err := sqlite.NewExecutionRepository(w.db.DB).List(w.ctx, persistence.ExecutionFilter{TaskID: &task, PageSize: 100})
	require.NoError(w.t, err)
	return len(rows)
}

// refused waits until the task's n-th run is over and the scheduler has it back.
func (w *forgeWorld) refused(task string, n int) *persistence.Task {
	w.t.Helper()
	var got *persistence.Task
	w.eventually("the refused run", func() bool {
		if w.runs(task) < n || w.exec.IsExecuting(task) {
			return false
		}
		var err error
		got, err = w.tasks.Get(w.ctx, task)
		require.NoError(w.t, err)
		return got.Status == persistence.TaskStatusQueued || got.Status == persistence.TaskStatusFailed
	})
	return got
}

func TestMissionTask1365_WaitsForTheDependenciesAndRuns(t *testing.T) {
	w := needing(t)
	m := w.start(StartParams{})
	w.model.then(onIssueWith("guarded", 7))
	w.scan()
	id := w.only(m.ID).ID
	got := w.refused(id, 1)
	require.Equal(t, persistence.TaskStatusQueued, got.Status, "%s", deref(got.LastError))
	require.Equal(t, 1, got.Attempt, "nothing ran, so no attempt is spent")
	require.Contains(t, deref(got.LastError), "vornikctl deps install p1")
	require.Contains(t, deref(got.LastError), "retry held until")
	require.NotContains(t, deref(got.LastError), "circuit")

	require.NoError(t, w.svc.Say(w.ctx, m.ID, "how is it going?"))
	w.scan()
	require.Contains(t, w.model.seen(), "waits for the project's dependencies")

	w.install()
	require.Equal(t, 1, w.runs(id), "the task must be held, not tried again at every poll")
	w.pass(6 * time.Minute)
	w.waitStatus(id, persistence.TaskStatusCompleted)
	require.Len(t, w.drafts(), 1)
	done, err := w.tasks.Get(w.ctx, id)
	require.NoError(t, err)
	require.Equal(t, 1, done.Attempt)
}

func TestMissionTask1365_GivesUpAndIsNoTryAtTheIssue(t *testing.T) {
	w := needing(t)
	w.pages([]forge.Issue{openIssue(7, "Dripping tap")})
	m := w.start(StartParams{})
	w.model.then(onIssueWith("guarded", 7))
	w.scan()
	id := w.only(m.ID).ID
	for n := 1; n <= 6; n++ {
		got := w.refused(id, n)
		require.Equal(t, persistence.TaskStatusQueued, got.Status)
		require.Equal(t, 1, got.Attempt)
		w.pass(6 * time.Minute)
	}
	w.waitStatus(id, persistence.TaskStatusFailed)
	failed, err := w.tasks.Get(w.ctx, id)
	require.NoError(t, err)
	require.Equal(t, persistence.TaskFailureClassDependenciesMissing, deref(failed.LastErrorClass))

	w.pass(time.Minute) // a failed task's event waits for a continuation
	w.scan()
	said := w.transcript(m.ID)
	require.Contains(t, said, "It never started")
	require.Contains(t, said, "vornikctl deps install p1")
	require.Contains(t, w.look(m, nil), "1 open issues of o/r that this mission may take")

	// The same end after a run that did something is a try.
	worked := &persistence.Execution{ID: persistence.GenerateID("exec"), TaskID: id, ProjectID: testProject, WorkflowID: "guarded",
		Status: persistence.ExecutionStatusFailed, CompletedSteps: []string{"run"}, CreatedAt: w.now(), UpdatedAt: w.now()}
	require.NoError(t, sqlite.NewExecutionRepository(w.db.DB).Create(w.ctx, worked))
	require.Contains(t, w.look(m, nil), "1 that an earlier task of this project worked on (#7)")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
