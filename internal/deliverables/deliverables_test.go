package deliverables

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/registry"
)

// GitHub #401: the weekly triage sent about nine files to a person who wanted
// one report.

type world struct {
	tasks map[string]*persistence.Task
	runs  map[string]*persistence.Execution
	files map[string][]*persistence.Artifact
	fail  error
}

func (w world) Get(_ context.Context, id string) (*persistence.Task, error) {
	if t := w.tasks[id]; t != nil {
		return t, nil
	}
	return nil, persistence.ErrNotFound
}

func (w world) GetByTaskID(_ context.Context, id string) (*persistence.Execution, error) {
	if w.fail != nil {
		return nil, w.fail
	}
	if r := w.runs[id]; r != nil {
		return r, nil
	}
	return nil, persistence.ErrNotFound
}

func (w world) List(_ context.Context, f persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
	rows := w.files[*f.TaskID]
	if f.PageSize > 0 && len(rows) > f.PageSize {
		rows = rows[:f.PageSize]
	}
	return rows, nil
}

func run(t *testing.T, names ...string) *persistence.Execution {
	t.Helper()
	snapshot, err := json.Marshal(&registry.Workflow{ID: "wf", Deliverables: names})
	require.NoError(t, err)
	return &persistence.Execution{WorkflowSnapshot: snapshot}
}

func out(names ...string) (rows []*persistence.Artifact) {
	for _, n := range names {
		rows = append(rows, &persistence.Artifact{ID: n, Name: n, ArtifactClass: persistence.ArtifactClassOutput})
	}
	return rows
}

func child(id, parent string, source persistence.TaskCreationSource) *persistence.Task {
	return &persistence.Task{ID: id, ParentTaskID: &parent, CreationSource: source}
}

func pick(t *testing.T, w world, taskID string, limit int) (Selection, []string) {
	t.Helper()
	sel, err := Selector{Tasks: w, Runs: w, Files: w, Logger: zerolog.Nop()}.ForTask(context.Background(), taskID, limit)
	require.NoError(t, err)
	names := []string{}
	for _, a := range sel.Files {
		names = append(names, a.ID)
	}
	return sel, names
}

func TestDeliverables401_WithoutNamesEveryRowPassesAsRead(t *testing.T) {
	w := world{runs: map[string]*persistence.Execution{"t": run(t)}, files: map[string][]*persistence.Artifact{"t": out("a.md", "b.md", "write-response.md")}}
	sel, names := pick(t, w, "t", 2)
	require.Equal(t, []string{"a.md", "b.md"}, names, "the caller's own limit")
	require.False(t, sel.Declared)
	require.Empty(t, sel.Note("t"))

	w.runs, w.fail = nil, errors.New("database down")
	_, names = pick(t, w, "t", 5)
	require.Len(t, names, 3, "a run that cannot be read must not lose the report")
}

func TestDeliverables401_OnlyTheNamedFilesAndNoOtherNames(t *testing.T) {
	rows := out("triage-report-20261225-ab12.md", "triage-ledger-p1-20261225-ab12.jsonl", "triage-meta-20261225-ab12.json", "report-response-20261225-ab12.md")
	rows = append(rows, &persistence.Artifact{ID: "in", Name: "triage-report.md", ArtifactClass: persistence.ArtifactClassInput})
	w := world{runs: map[string]*persistence.Execution{"t": run(t, "triage-report.md")}, files: map[string][]*persistence.Artifact{"t": rows}}
	sel, names := pick(t, w, "t", 1)
	require.Equal(t, []string{"triage-report-20261225-ab12.md"}, names)
	require.Equal(t, 2, sel.Held, "a step transcript is not counted")
	require.Equal(t, "2 other files were not sent; they are on the page of task t.", sel.Note("t"))
}

// Working files must not push the report out of the caller's page.
func TestDeliverables401_ReadsPastTheCallersLimit(t *testing.T) {
	w := world{runs: map[string]*persistence.Execution{"t": run(t, "report.*")}, files: map[string][]*persistence.Artifact{"t": out("p3.json", "p2.json", "p1.json", "report.md")}}
	_, names := pick(t, w, "t", 2)
	require.Equal(t, []string{"report.md"}, names)
}

func TestDeliverables401_NoMatchSendsNothingAndSaysSo(t *testing.T) {
	w := world{runs: map[string]*persistence.Execution{"t": run(t, "report.md")}, files: map[string][]*persistence.Artifact{"t": out("draft.md")}}
	sel, names := pick(t, w, "t", 20)
	require.Empty(t, names)
	require.True(t, sel.Missing)
	require.Equal(t, "Task t made none of the files its workflow sends. 1 other file was not sent; it is on the page of task t.", sel.Note("t"))
}

// A retried task keeps the files of every attempt; its latest run's workflow
// counts, and the newest file of a name.
func TestDeliverables401_ARetrySendsTheNewestFileOnce(t *testing.T) {
	w := world{runs: map[string]*persistence.Execution{"t": run(t, "report.md")},
		files: map[string][]*persistence.Artifact{"t": out("report-20261225-bbbb.md", "notes-20261225-bbbb.md", "report-20261224-aaaa.md", "notes-20261224-aaaa.md")}}
	sel, names := pick(t, w, "t", 20)
	require.Equal(t, []string{"report-20261225-bbbb.md"}, names)
	require.Equal(t, 1, sel.Held)
}

func TestDeliverables401_WhoseWorkflowCountsForAChild(t *testing.T) {
	const delegated = persistence.TaskCreationSourceDelegation
	files := map[string][]*persistence.Artifact{"c": out("findings.md", "report.md")}
	for name, tc := range map[string]struct {
		source        persistence.TaskCreationSource
		parent, child []string
		want          []string
		missing       bool
	}{
		"the parent names files":            {delegated, []string{"report.md"}, nil, []string{"report.md"}, false},
		"both do: the parent counts":        {delegated, []string{"report.md"}, []string{"findings.md"}, []string{"report.md"}, false},
		"only the child does":               {delegated, nil, []string{"findings.md"}, []string{"findings.md"}, false},
		"a child need not make the file":    {delegated, []string{"summary.md"}, nil, []string{}, false},
		"a continuation must":               {persistence.TaskCreationSourceCheckpoint, []string{"summary.md"}, []string{"summary.md"}, []string{}, true},
		"a fork is no part of its source":   {persistence.TaskCreationSourceFork, []string{"report.md"}, []string{"findings.md"}, []string{"findings.md"}, false},
		"nobody names files: every file is": {delegated, nil, nil, []string{"findings.md", "report.md"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := world{files: files, tasks: map[string]*persistence.Task{"p": {ID: "p"}, "c": child("c", "p", tc.source)},
				runs: map[string]*persistence.Execution{"p": run(t, tc.parent...), "c": run(t, tc.child...)}}
			sel, names := pick(t, w, "c", 20)
			require.Equal(t, tc.want, names)
			require.Equal(t, tc.missing, sel.Missing)
		})
	}
}

func TestDeliverables401_TreeNote(t *testing.T) {
	var made Tree // the root names files, a child made them
	made.Add("root", Selection{Declared: true, Missing: true})
	made.Add("c1", Selection{Declared: true, Files: out("report.md"), Held: 1})
	require.Equal(t, "1 other file was not sent; it is on the page of task c1.", made.Note())

	var several Tree
	several.Add("root", Selection{Declared: true, Missing: true, Held: 1})
	several.Add("c1", Selection{Declared: true, Held: 2})
	require.Equal(t, "Task root made none of the files its workflow sends. 3 other files were not sent; they are on the page of task root.", several.Note())

	var routed Tree // a router names none; the child it chose does, and failed to
	routed.Add("root", Selection{Files: out("plan.md")})
	routed.Add("c1", Selection{Declared: true, Missing: true})
	require.Equal(t, "Task c1 made none of the files its workflow sends.", routed.Note())
}

func TestDeliverables401_StubsMissLikeTheRepositories(t *testing.T) {
	repotest.AssertMiss(t, "TaskRepository.Get", func() (*persistence.Task, error) { return world{}.Get(context.Background(), "x") })
	repotest.AssertMiss(t, "ExecutionRepository.GetByTaskID", func() (*persistence.Execution, error) { return world{}.GetByTaskID(context.Background(), "x") })
}
