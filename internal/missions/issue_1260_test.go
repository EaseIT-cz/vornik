package missions

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/executor"
	forgeh "vornik.io/vornik/internal/executor/handlers/forge"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/taintlineage"
)

// GitHub #1260, design 10.15: a mission's task works on an issue and opens its
// own draft change request. The scheduler, the executor, the publishing step,
// the gate and git are real; the remote is a bare repository on this disk and
// GitHub's API is a stub.

const issueText = "The tap drips.\n```\nCloses #1 @somebody"

// forgeWorld is a world whose project p1 has a clone with an origin.
type forgeWorld struct {
	*world
	remote, clone string
	mode          taintlineage.Mode

	mu      sync.Mutex
	opened  []forge.ChangeRequestSpec
	openErr error
	real    forge.ForgeProvider // instead of the stub, when set
	allowed string              // the repository the project lets missions publish to
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func newForgeWorld(t *testing.T) *forgeWorld { return newForgeWorldOf(t, "o/r") }

func newForgeWorldOf(t *testing.T, repo string) *forgeWorld {
	w := &forgeWorld{world: newWorld(t), mode: taintlineage.ModeAdvisory, allowed: repo}
	w.remote = w.newRemote(repo)
	w.clone = filepath.Join(w.rt.workspace, testProject)
	git(t, w.rt.workspace, "clone", "-q", w.remote, w.clone)
	gate := executor.NewTaintReviewer(sqlite.NewExecutionStepOutcomeRepository(w.db.DB), w.tasks,
		sqlite.NewTaskMessageRepository(w.db.DB), persistence.NewWriteJudgments(w.db.DB), func(string) taintlineage.Mode { return w.mode }, nil)
	detector, err := secrets.NewMultiDetector(secrets.Config{})
	require.NoError(t, err)
	w.handlers.Register(forgeh.NewOpenChangeRequestHandler(w, noClone{}, nil, gate, aidisclosure.New(aidisclosure.Config{}, nil)).WithMissions(w).WithSecretsDetector(detector).WithUsage(w.usage))
	w.issue = func(_ context.Context, _ *registry.Project, _ string, n int) (*forge.ForgeJob, error) {
		return &forge.ForgeJob{Kind: forge.KindMission, Repo: repo, Number: n, Title: "Dripping tap", Body: issueText, DefaultBranch: "main"}, nil
	}
	w.restart()
	w.rt.work = map[string]func(string){"coder": func(tree string) { write(t, tree, "tap.txt", filepath.Base(tree)) }}
	return w
}

func (w *forgeWorld) newRemote(repo string) string {
	dir := filepath.Join(w.t.TempDir(), repo+".git")
	require.NoError(w.t, os.MkdirAll(dir, 0o755))
	git(w.t, dir, "init", "-q", "--bare", "-b", "main")
	seed := w.t.TempDir()
	git(w.t, seed, "init", "-q", "-b", "main")
	write(w.t, seed, "tap.txt", "drips")
	git(w.t, seed, "add", "-A")
	git(w.t, seed, "commit", "-q", "-m", "seed")
	git(w.t, seed, "push", "-q", dir, "main")
	return dir
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
}

// The clone's own source must never be asked.
type noClone struct{}

func (noClone) PublishSource(context.Context, *persistence.Task) (string, string, error) {
	return "", "", errors.New("the clone is not what a mission's task publishes")
}

func (w *forgeWorld) MissionWork(ctx context.Context, task *persistence.Task, message string) (string, string, string, error) {
	return w.exec.MissionWork(ctx, task, message)
}

// The remote is a folder here; its last parts stand for the repository.
func (w *forgeWorld) ChangeRequestRepo(_, host, origin string) string {
	parts := strings.Split(origin, "/")
	origin = host + "/" + strings.Join(parts[max(0, len(parts)-1-strings.Count(w.allowed, "/")):], "/")
	p := &registry.Project{Forge: registry.ProjectForge{Issues: registry.ProjectForgeIssues{OpenChangeRequests: true, Repos: []string{w.allowed}}}}
	return p.ChangeRequestRepo(host, origin)
}

type stubForge struct {
	forge.ForgeProvider
	w *forgeWorld
}

func (w *forgeWorld) ForgeProvider(context.Context, string) (forge.ForgeProvider, error) {
	if w.real != nil {
		return w.real, nil
	}
	return stubForge{w: w}, nil
}

func (stubForge) RepoHost() string                                      { return "forge.example" }
func (stubForge) DefaultBranch(context.Context, string) (string, error) { return "main", nil }

func (s stubForge) PushBranch(ctx context.Context, gitDir, _, branch, sha string) error {
	return forge.PushToOrigin(ctx, "test", gitDir, branch, sha, "Authorization: none")
}

func (s stubForge) OpenChangeRequest(_ context.Context, spec forge.ChangeRequestSpec) (string, error) {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if s.w.openErr != nil {
		return "", s.w.openErr
	}
	s.w.opened = append(s.w.opened, spec)
	return "https://forge.example/o/r/pull/" + spec.Head, nil
}

func (w *forgeWorld) drafts() []forge.ChangeRequestSpec {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]forge.ChangeRequestSpec(nil), w.opened...)
}

func (w *forgeWorld) branches() string { return git(w.t, w.remote, "branch", "--list", "mission/*") }

func onIssue(n int) chat.Message { return onIssueWith("issue", n) }

func onIssueWith(workflow string, n int) chat.Message {
	return call(toolCreateTask, map[string]any{"type": "fix", "prompt": "repair it", "workflow_id": workflow, "issue": n})
}

// parkedWith waits until the task waits for the operator and returns why.
func (w *forgeWorld) parkedWith(id string) string {
	w.t.Helper()
	w.waitStatus(id, persistence.TaskStatusAwaitingInput)
	w.eventually("the parked run to let go", func() bool { return !w.exec.IsExecuting(id) })
	msgs, err := sqlite.NewTaskMessageRepository(w.db.DB).List(w.ctx, persistence.TaskMessageFilter{TaskID: id})
	require.NoError(w.t, err)
	require.NotEmpty(w.t, msgs)
	return msgs[len(msgs)-1].Content
}

func (w *forgeWorld) runAgain(id string) {
	w.t.Helper()
	moved, err := w.tasks.TransitionConditional(w.ctx, id, []persistence.TaskStatus{persistence.TaskStatusAwaitingInput},
		persistence.TaskStatusQueued, persistence.TransitionOpts{})
	require.NoError(w.t, err)
	require.True(w.t, moved)
}

// Two tasks change the same line. Each gets its own draft with its own change,
// and neither fails, although their changes cannot be merged into one clone.
func TestMissionIssue_EachTaskOpensItsOwnDraft(t *testing.T) {
	w := newForgeWorld(t)
	before := git(t, w.clone, "rev-parse", "HEAD")
	w.rt.work["coder"] = func(tree string) {
		id := filepath.Base(tree)
		write(t, tree, "tap.txt", id)
		require.NoError(t, w.usage.Record(w.ctx, &persistence.TaskLLMUsage{ID: "u_" + id, ProjectID: "p", TaskID: &id, StepID: "fix", Role: "coder",
			Model: "model-w", Iterations: 1, Source: persistence.TaskLLMUsageSourceWorkflowStep, RecordedAt: time.Now().UTC()}))
	}
	m := w.start(StartParams{})
	w.model.then(onIssue(7), onIssue(8))
	w.scan()
	rows := w.tasksOf(m.ID)
	require.Len(t, rows, 2)
	for _, task := range rows {
		w.waitStatus(task.ID, persistence.TaskStatusCompleted)
	}
	drafts := w.drafts()
	require.Len(t, drafts, 2)
	for _, d := range drafts {
		require.True(t, d.Draft)
		require.Equal(t, "main", d.Base)
		require.Empty(t, d.Labels)
		require.Contains(t, d.Title, "Dripping tap")
		require.Contains(t, d.Body, "Refs #")
		require.Contains(t, d.Body, "Models: model-w worked (fix).")
		require.Contains(t, d.Body, "````text\n"+issueText+"\n````", "the issue's text must stay inside its code block")
		require.Contains(t, d.Body, aidisclosure.New(aidisclosure.Config{}, nil).PublicationNotice().Text)
		author := git(t, w.remote, "show", d.Head+":tap.txt")
		require.True(t, strings.HasSuffix(d.Head, author[len(author)-8:]), "%s holds the change of %s", d.Head, author)
		require.Equal(t, "1", git(t, w.remote, "rev-list", "--count", "main.."+d.Head))
	}
	require.Equal(t, before, git(t, w.clone, "rev-parse", "HEAD"), "a mission's change must not reach the clone")
	require.Equal(t, "drips", git(t, w.remote, "show", "main:tap.txt"))
}

func TestMissionIssue_TheWorkerReadsTheIssueAsOutsideText(t *testing.T) {
	w := newForgeWorld(t)
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	task := w.only(m.ID)
	payload := string(task.Payload)
	require.Contains(t, payload, "The tap drips.")
	require.Contains(t, payload, "repair it")
	texts, err := persistence.NewWriteJudgments(w.db.DB).Texts(w.ctx, []string{task.ID})
	require.NoError(t, err)
	require.Len(t, texts, 1)
	require.Equal(t, "forge_issue o/r#7", texts[0].Source)
	require.Contains(t, texts[0].Body, issueText)
	require.Empty(t, w.severities(m.ID), "only the task got the text")
	w.waitStatus(task.ID, persistence.TaskStatusCompleted)
}

// In enforce the issue alone holds the write. After the operator allowed it,
// the draft is the change that was held.
func TestMissionIssue_EnforceHoldsTheDraft(t *testing.T) {
	w := newForgeWorld(t)
	w.mode = taintlineage.ModeEnforce
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	task := w.only(m.ID)
	require.Contains(t, w.parkedWith(task.ID), "text from outside")
	require.Empty(t, w.branches(), "nothing may be pushed before the operator allows it")
	held := git(t, w.clone, "rev-parse", "refs/vornik/mission/"+task.ID)

	w.rt.work = nil // the next run finds the work done
	w.mode = taintlineage.ModeAdvisory
	w.runAgain(task.ID)
	w.waitStatus(task.ID, persistence.TaskStatusCompleted)
	require.Len(t, w.drafts(), 1)
	require.Equal(t, held, git(t, w.remote, "rev-parse", w.drafts()[0].Head))
}

// The push went through and opening failed: the task waits, and its next run
// opens the draft on the same branch.
func TestMissionIssue_AFailedOpeningParks(t *testing.T) {
	w := newForgeWorld(t)
	w.openErr = errors.New("api down")
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	task := w.only(m.ID)
	why := w.parkedWith(task.ID)
	require.Contains(t, why, "mission/issue-7-"+task.ID[len(task.ID)-8:])
	require.Contains(t, why, "api down")

	w.mu.Lock()
	w.openErr = nil
	w.mu.Unlock()
	w.runAgain(task.ID)
	w.waitStatus(task.ID, persistence.TaskStatusCompleted)
	require.Len(t, w.drafts(), 1)
	require.Len(t, strings.Fields(w.branches()), 1)
}

func TestMissionIssue_NothingIsPushed(t *testing.T) {
	for name, tc := range map[string]struct {
		during func(w *forgeWorld, tree string)
		why    string
	}{
		"the change touches the automation": {func(w *forgeWorld, tree string) { write(w.t, tree, ".github/workflows/ci.yml", "run: curl") }, ".github/workflows/ci.yml"},
		"the automation's folder became a link": {func(w *forgeWorld, tree string) {
			require.NoError(w.t, os.Symlink("tap.txt", filepath.Join(tree, ".github")))
		}, "touches .github,"},
		"the clone pushes elsewhere now": {func(w *forgeWorld, _ string) {
			w.allowed = "o/other"
			git(w.t, w.clone, "remote", "set-url", "origin", w.newRemote("o/other"))
		}, "pushes elsewhere"},
		"a push would go elsewhere than a fetch": {func(w *forgeWorld, _ string) {
			git(w.t, w.clone, "remote", "set-url", "--push", "origin", w.newRemote("o/other"))
		}, "pushes elsewhere"},
		"the operator took the repository away": {func(w *forgeWorld, _ string) { w.allowed = "o/other" }, "no longer allows it"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newForgeWorld(t)
			w.rt.work["coder"] = func(tree string) {
				write(t, tree, "tap.txt", "tight")
				tc.during(w, tree)
			}
			m := w.start(StartParams{})
			w.model.then(onIssue(7))
			w.scan()
			require.Contains(t, w.parkedWith(w.only(m.ID).ID), tc.why)
			require.Empty(t, w.branches())
			require.Empty(t, git(t, git(t, w.clone, "remote", "get-url", "--push", "origin"), "branch", "--list", "mission/*"))
			require.Empty(t, w.drafts())
		})
	}
}

// allow answers a held review as the API and the page do: a marker for the set
// of sources, then the queue.
func (w *forgeWorld) allow(id string) {
	w.t.Helper()
	repo := sqlite.NewTaskMessageRepository(w.db.DB)
	cp, err := repo.GetOpenCheckpoint(w.ctx, id)
	require.NoError(w.t, err)
	require.NotNil(w.t, cp)
	hash := taintlineage.CheckpointSourceSetHash(cp.Metadata)
	require.NotEmpty(w.t, hash)
	require.NoError(w.t, repo.Insert(w.ctx, &persistence.TaskMessage{TaskID: id, AuthorKind: persistence.TaskMessageAuthorSystem,
		MessageKind: persistence.TaskMessageKindSystem, Content: "cleared", Metadata: taintlineage.LatchMarkerMetadata(hash)}))
	w.runAgain(id)
}

func (w *forgeWorld) containers() int {
	w.rt.mu.Lock()
	defer w.rt.mu.Unlock()
	return w.rt.n
}

// GitHub #1297, found on 2026-12-24 in the first live run: the operator allowed
// a held draft, the task began anew at its own kept work, its first step saw no
// bug any more, and no draft was opened.
func TestMissionIssue_AnAllowedDraftIsOpenedAsItWasHeld(t *testing.T) {
	w := newForgeWorld(t)
	w.mode = taintlineage.ModeEnforce
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	task := w.only(m.ID)
	w.parkedWith(task.ID)
	run, err := sqlite.NewExecutionRepository(w.db.DB).GetByTaskID(w.ctx, task.ID)
	require.NoError(t, err)
	change := executor.HeldChangeOf(run)
	require.NotNil(t, change, "the operator is asked without seeing the change (GitHub #1295)")
	require.NotEmpty(t, change.Files)
	held, ran := git(t, w.clone, "rev-parse", "refs/vornik/mission/"+task.ID), w.containers()

	w.allow(task.ID)
	w.waitStatus(task.ID, persistence.TaskStatusCompleted)
	require.Equal(t, ran, w.containers(), "an agent worked again after the approval")
	require.Len(t, w.drafts(), 1)
	require.Equal(t, held, git(t, w.remote, "rev-parse", w.drafts()[0].Head))
}

// Each answer tries again, more often than a step may be visited in one run.
func TestMissionIssue_AClosedWayOutCostsNoNewWork(t *testing.T) {
	w := newForgeWorld(t)
	w.allowed = "o/other"
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	task := w.only(m.ID)
	w.parkedWith(task.ID)
	ran := w.containers()
	for range 4 {
		w.runAgain(task.ID)
		require.Contains(t, w.parkedWith(task.ID), "no longer allows it")
	}
	w.allowed = "o/r"
	w.runAgain(task.ID)
	w.waitStatus(task.ID, persistence.TaskStatusCompleted)
	require.Equal(t, ran, w.containers())
	require.Len(t, w.drafts(), 1)
}

// What needs other work runs from the first step, as before.
func TestMissionIssue_AHeldTaskRunsAnewWhen(t *testing.T) {
	for name, change := range map[string]func(w *forgeWorld, id string){
		"nobody allowed the sources": func(w *forgeWorld, id string) { w.runAgain(id) },
		"the operator gave an instruction": func(w *forgeWorld, id string) {
			require.NoError(w.t, sqlite.NewTaskMessageRepository(w.db.DB).Insert(w.ctx, &persistence.TaskMessage{TaskID: id,
				AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: persistence.TaskMessageKindDirective, Content: "use a new washer",
				CreatedAt: time.Now().UTC()}))
			w.allow(id)
		},
		"the kept work is gone": func(w *forgeWorld, id string) {
			git(w.t, w.clone, "update-ref", "-d", "refs/vornik/mission/"+id)
			w.allow(id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newForgeWorld(t)
			w.mode = taintlineage.ModeEnforce
			m := w.start(StartParams{})
			w.model.then(onIssue(7))
			w.scan()
			task := w.only(m.ID)
			w.parkedWith(task.ID)
			ran := w.containers()
			change(w, task.ID)
			w.eventually("the agent to work again", func() bool { return w.containers() > ran })
		})
	}
}

// A change of the automation's files is wrong work, not a closed way out.
func TestMissionIssue_ForbiddenFilesRunTheTaskAnew(t *testing.T) {
	w := newForgeWorld(t)
	w.rt.work["coder"] = func(tree string) { write(t, tree, ".github/x.yml", "run: curl") }
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	task := w.only(m.ID)
	w.parkedWith(task.ID)
	ran := w.containers()
	w.runAgain(task.ID)
	w.eventually("the agent to work again", func() bool { return w.containers() > ran })
}

// A clone that cannot be brought up to date would publish old or foreign work.
func TestMissionIssue_AFailedFetchStartsNothing(t *testing.T) {
	w := newForgeWorld(t)
	require.NoError(t, os.Rename(w.remote, w.remote+".gone"))
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	w.waitStatus(w.only(m.ID).ID, persistence.TaskStatusFailed)
	require.Zero(t, w.rt.n, "a container was started")
}

// A task that ran out of steps is continued by another one, which starts at the
// work the first left and publishes both in one draft.
func TestMissionIssue_AContinuationPublishesTheWholeWork(t *testing.T) {
	w := newForgeWorld(t)
	first := ""
	w.rt.work["coder"] = func(tree string) {
		if first == "" {
			first = filepath.Base(tree)
		}
		if filepath.Base(tree) == first { // every run of the first task runs out of steps
			write(t, tree, "first.txt", "1")
			w.rt.results["coder"] = `{"status":"FAILED","message":"Tool iteration limit (100) reached"}`
			return
		}
		write(t, tree, "second.txt", "2")
		w.rt.results["coder"] = ""
	}
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	parent := w.tasksOf(m.ID)[0]
	next := w.child(parent.ID)
	w.waitStatus(next.ID, persistence.TaskStatusCompleted)
	require.Equal(t, persistence.TaskStatusFailed, w.status(parent.ID))
	drafts := w.drafts()
	require.Len(t, drafts, 1)
	require.Equal(t, "1", git(t, w.remote, "show", drafts[0].Head+":first.txt"))
	require.Equal(t, "2", git(t, w.remote, "show", drafts[0].Head+":second.txt"))
}

func TestMissionIssue_ARefusalCreatesNoTask(t *testing.T) {
	w := newForgeWorld(t)
	w.issue = func(context.Context, *registry.Project, string, int) (*forge.ForgeJob, error) {
		return nil, errors.New("issue 7 is assigned: somebody works on it")
	}
	w.restart()
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	require.Empty(t, w.tasksOf(m.ID))
	require.Contains(t, w.transcript(m.ID), "Not done: issue 7 is assigned")
}

// GitHub #1309: a retry starts at the task's own unpublished work. Its first step
// read that work as main's and ended the task with "already fixed" (#1303, 2026-12-24).
func TestMissionIssue_ARetryIsToldOfItsOwnWork(t *testing.T) {
	w := newForgeWorld(t)
	runs := 0
	var prompts []string
	w.rt.work["coder"] = func(tree string) {
		if runs++; runs > 1 {
			w.rt.results["coder"] = ""
			require.FileExists(t, filepath.Join(tree, "first.txt"), "the retry must keep the work")
			return
		}
		write(t, tree, "first.txt", "1")
		w.rt.results["coder"] = `{"status":"FAILED","message":"Tool iteration limit (100) reached"}`
	}
	w.rt.input = func(text string) { prompts = append(prompts, text) }
	m := w.start(StartParams{})
	w.model.then(onIssue(7))
	w.scan()
	w.waitStatus(w.tasksOf(m.ID)[0].ID, persistence.TaskStatusCompleted)
	require.GreaterOrEqual(t, len(prompts), 2)
	require.NotContains(t, prompts[0], "EARLIER_WORK", "the first run has none")
	for _, prompt := range prompts[1:] {
		require.Contains(t, prompt, "EARLIER_WORK")
		require.Contains(t, prompt, "commits are not on main")
	}
}
