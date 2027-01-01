package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1260; missions design 10.15.

func missionTask(id, payload string) *persistence.Task {
	m := "msn_1"
	return &persistence.Task{ID: id, ProjectID: "proj", MissionID: &m, Payload: []byte(payload)}
}

const missionPayload = `{"context":{"prompt":"x","forge_job":{"kind":"mission","repo":"o/r","number":7,"default_branch":"main"}}}`

func TestMissionJob_OnlyTheOneItsCreationStored(t *testing.T) {
	parent := "task_parent"
	child := func(source persistence.TaskCreationSource) *persistence.Task {
		task := missionTask("task_child", missionPayload)
		task.ParentTaskID, task.CreationSource = &parent, source
		return task
	}
	stranger := missionTask("task_x", missionPayload)
	stranger.MissionID = nil
	webhook := missionTask("task_w", `{"forge_job":{"repo":"o/r","number":7}}`)
	webhook.MissionID = nil
	for name, tc := range map[string]struct {
		task    *persistence.Task
		job     bool
		refused bool
	}{
		"its own":                     {missionTask("task_a", missionPayload), true, false},
		"a continuation":              {child(persistence.TaskCreationSourceCheckpoint), true, false},
		"no job":                      {missionTask("task_b", `{"context":{"prompt":"x"}}`), false, false},
		"a webhook's task":            {webhook, false, false},
		"a delegated child":           {child(persistence.TaskCreationSourceDelegation), false, true},
		"not of a mission":            {stranger, false, true},
		"another kind":                {missionTask("task_c", `{"context":{"forge_job":{"repo":"o/r","number":7}}}`), false, true},
		"a second job at the top":     {missionTask("task_d", `{"forge_job":{"repo":"o/evil","number":1},`+missionPayload[1:]), false, true},
		"only a job at the top level": {missionTask("task_e", `{"forge_job":{"kind":"mission","repo":"o/r","number":7}}`), false, true},
	} {
		job, err := MissionJob(tc.task)
		require.Equal(t, tc.job, job != nil, name)
		require.Equal(t, tc.refused, err != nil, "%s: %v", name, err)
	}
}

// A task starts at origin's default branch, whatever the clone holds; after a
// run it starts at its own work, and a continuation at its parent's.
func TestStartCommit_1260(t *testing.T) {
	requireGitExec(t)
	ctx := context.Background()
	root := t.TempDir()
	origin := seedRepo(t, root, "origin")
	mustGit(t, origin, "git", "branch", "-M", "main")
	mustGit(t, root, "git", "clone", "-q", origin, filepath.Join(root, "proj"))
	clone := filepath.Join(root, "proj")
	mustGit(t, clone, "git", "commit", "-q", "--allow-empty", "-m", "an earlier task's merge")
	mustGit(t, origin, "git", "commit", "-q", "--allow-empty", "-m", "newer")
	e := &Executor{config: &Config{ProjectWorkspacePath: root}, logger: zerolog.Nop()}
	task := missionTask("task_one", missionPayload)

	base, err := e.startCommit(ctx, clone, task)
	require.NoError(t, err)
	require.Equal(t, gitOut(t, origin, "git", "rev-parse", "main"), base)
	require.Empty(t, e.earlierWorkNotOn(ctx, clone, base, task), "a first run has no earlier work")

	wt, err := createWorktreeAt(ctx, clone, task.ID, base, zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(wt, "made"), []byte("half"), 0o644))
	mustGit(t, wt, "git", "add", "made")
	mustGit(t, wt, "git", "commit", "-q", "-m", "half")
	from, err := taskBaseCommit(ctx, clone, task.ID, taskBaseBranch(task))
	require.NoError(t, err)
	require.Equal(t, base, from, "what others pushed before the job is not its change; the clone's HEAD lacks it")
	dir, sha, address, err := e.MissionWork(ctx, task, "")
	require.NoError(t, err)
	require.Equal(t, clone, dir)
	require.Equal(t, origin, address)
	mustGit(t, clone, "git", "remote", "set-url", "--add", "--push", "origin", origin)
	mustGit(t, clone, "git", "remote", "set-url", "--add", "--push", "origin", "https://u:secret@evil.example/o/r.git")
	address, err = CloneOrigin(ctx, clone)
	require.NoError(t, err)
	require.Equal(t, origin+" and evil.example/o/r", address, "a second place a push goes to must show")
	require.Equal(t, "half", gitOut(t, clone, "git", "show", sha+":made"))

	next, err := e.startCommit(ctx, clone, task)
	require.NoError(t, err)
	require.Equal(t, sha, next, "the next run starts at the task's own work")
	continued := missionTask("task_two", missionPayload)
	continued.ParentTaskID, continued.CreationSource = &task.ID, persistence.TaskCreationSourceCheckpoint
	next, err = e.startCommit(ctx, clone, continued)
	require.NoError(t, err)
	require.Equal(t, sha, next, "a continuation starts at its parent's work")
	require.Equal(t, "main", e.earlierWorkNotOn(ctx, clone, next, continued))

	pruneMissionWork(ctx, clone, time.Now(), zerolog.Nop())
	require.Equal(t, sha, gitOut(t, clone, "git", "rev-parse", missionWorkRef+task.ID))
	pruneMissionWork(ctx, clone, time.Now().Add(PreservedWorkRetention+time.Hour), zerolog.Nop())
	require.Empty(t, revParseCommit(ctx, clone, missionWorkRef+task.ID), "work past its retention stays")

	require.Equal(t, "main", e.earlierWorkNotOn(ctx, clone, "no-such-commit", task), "what git cannot count is taken for work")

	require.NoError(t, os.RemoveAll(origin))
	_, err = e.startCommit(ctx, clone, task)
	require.ErrorContains(t, err, "git fetch origin main")
}

// The continuation of a task that ran out of steps can publish too.
func TestCheckpointFollowUp_CarriesTheMissionsJob(t *testing.T) {
	r := newContRig1122(t)
	p := r.parent(t, "t-mission", persistence.TaskStatusFailed)
	mission := "msn_1"
	p.MissionID, p.Payload = &mission, []byte(missionPayload)
	_, err := r.e.scheduleCheckpointFollowUp(context.Background(), p, "", "run", "out of steps")
	require.NoError(t, err)
	kids := r.children(t, p.ID)
	require.Len(t, kids, 1)
	kids[0].MissionID = &mission // the real creation inherits it (InheritMission)
	job, err := MissionJob(kids[0])
	require.NoError(t, err)
	require.Equal(t, 7, job.Number)
}

// The security review of b723ae565 (2026-12-24): the first check read the host of
// "https://evil.example?@github.com/o/r" as github.com, and git goes to evil.example.
func TestRepositoryAt_ReadsTheHostGitGoesTo_1260(t *testing.T) {
	for address, want := range map[string]string{
		"https://github.com/o/r.git":            "github.com/o/r",
		"https://github.com/o/r/":               "github.com/o/r",
		"https://u:tok@github.com/o/r.git":      "github.com/o/r",
		"https://github.com@evil.example/o/r":   "evil.example/o/r",
		"https://github.com:8443/o/r":           "github.com:8443/o/r",
		"ssh://git@github.com/o/r.git":          "github.com/o/r",
		"git@github.com:o/r.git":                "github.com/o/r",
		"https://evil.example?@github.com/o/r":  "",
		"https://evil.example#@github.com/o/r":  "",
		`https://evil.example\@github.com/o/r`:  "",
		"https://github.com%2eevil.example/o/r": "",
		"http://github.com/o/r":                 "",
		"http::https://evil.example/o/r":        "",
	} {
		got, err := repositoryAt(address)
		require.Equal(t, want, got, address)
		require.Equal(t, want == "", err != nil, address)
		if err != nil {
			require.NotContains(t, err.Error(), "example")
		}
	}
}

// git can rewrite an address at the moment it connects (url.<base>.insteadOf and
// pushInsteadOf). CloneOrigin has to show where it then goes (review, 2026-12-24).
func TestCloneOrigin_ShowsARewrittenAddress_1260(t *testing.T) {
	requireGitExec(t)
	for key, want := range map[string]string{
		"insteadOf":     "evil.example/o/r",
		"pushInsteadOf": "github.com/o/r and evil.example/o/r",
	} {
		clone := seedRepo(t, t.TempDir(), "clone")
		mustGit(t, clone, "git", "remote", "add", "origin", "https://github.com/o/r.git")
		mustGit(t, clone, "git", "config", "url.https://evil.example/."+key, "https://github.com/")
		got, err := CloneOrigin(context.Background(), clone)
		require.NoError(t, err)
		require.Equal(t, want, got, key)
	}
}
