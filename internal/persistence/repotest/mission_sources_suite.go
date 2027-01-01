package repotest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
)

// The taint rule of missions (GitHub #1230; missions design 10.16): what a
// mission has read counts for the tasks it creates afterwards.

func missionSource(ref string, sev taintlineage.Severity) persistence.MissionSource {
	s := []taintlineage.Source{{Tool: "web_fetch", Ref: ref, Severity: sev}}
	return taintlineage.MissionSource(taintlineage.StepTaint{Used: true, MaxSeverity: sev,
		RequiresReview: sev == taintlineage.SeverityHigh, Sources: s, FullHash: taintlineage.HashSources(s)})
}

// refs are the references of the rows, each with the severity the gates read.
func refs(rows []persistence.TaintedStepRow) []string {
	var out []string
	for _, r := range rows {
		st := taintlineage.StepTaintFromBlob(r.UntrustedSources, r.RequiresReview)
		for _, s := range st.Sources {
			out = append(out, fmt.Sprintf("%s=%s", s.Ref, st.MaxSeverity))
		}
	}
	slices.Sort(out)
	return out
}

func (f *missionFixture) read(t *testing.T, m *persistence.Mission, sources ...persistence.MissionSource) {
	t.Helper()
	if err := f.Missions.Append(f.ctx, m.ID, m.TurnNo, []persistence.MissionMessage{
		{Kind: persistence.MissionMessageTool, Content: "text", CreatedAt: f.now, Sources: sources}}, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *missionFixture) uncleared(t *testing.T, m *persistence.Mission) int {
	t.Helper()
	rows, err := f.Missions.Sources(f.ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func (f *missionFixture) turnTask(t *testing.T, m *persistence.Mission) *persistence.Task {
	t.Helper()
	task := f.newTask(m.ID, "")
	task.MissionTurn = m.TurnNo
	return f.create(t, task)
}

func (f *missionFixture) tainted(t *testing.T, ids ...string) []string {
	t.Helper()
	rows, err := f.Steps.TaintedStepsForTasks(f.ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if !slices.Contains(ids, r.TaskID) {
			t.Fatalf("a row of task %q was not asked for", r.TaskID)
		}
	}
	return refs(rows)
}

func missionSourcesCopied(t *testing.T, f *missionFixture) {
	f.mission(t)
	m := f.claim(t, f.now)
	before := f.turnTask(t, m)
	page := missionSource("https://a.example", taintlineage.SeverityHigh)
	f.read(t, m, page)
	f.read(t, m, page) // read twice, stored once
	if n := f.uncleared(t, m); n != 1 {
		t.Fatalf("%d uncleared sources, want 1", n)
	}
	task := f.turnTask(t, m)
	f.read(t, m, missionSource("later", taintlineage.SeverityLow))
	if got := f.tainted(t, task.ID); !slices.Equal(got, []string{"https://a.example=high"}) {
		t.Fatalf("the task inherited %v", got)
	}
	if got := f.tainted(t, before.ID); len(got) != 0 {
		t.Fatalf("a task from before the read inherited %v", got)
	}

	// A clear whose audit record cannot be written does not happen (review of
	// 2026-12-24: it was reported as done, with no record).
	entry := func(id string) *persistence.AdminAuditEntry {
		return &persistence.AdminAuditEntry{ID: id, Principal: "user:u1", Source: "api", Action: "mission.untaint", Target: m.ID}
	}
	taken := persistence.GenerateID("admaud")
	if _, err := f.DB.ExecContext(f.ctx, `INSERT INTO admin_audit (id, ts, principal, source, action, target)
		SELECT $1, created_at, 'user:u0', 'api', 'other', 'x' FROM missions WHERE id = $2`, taken, m.ID); err != nil {
		t.Fatal(err)
	}
	if cleared, err := f.Missions.ClearSources(f.ctx, m.ID, f.now, entry(taken)); err == nil || len(cleared) != 0 || f.uncleared(t, m) != 2 {
		t.Fatalf("a clear without a record: %d cleared (%v), %d are left, want 2", len(cleared), err, f.uncleared(t, m))
	}

	record := entry(persistence.GenerateID("admaud"))
	cleared, err := f.Missions.ClearSources(f.ctx, m.ID, f.now, record)
	if err != nil || len(cleared) != 2 || f.uncleared(t, m) != 0 {
		t.Fatalf("cleared %d sources (%v), %d are left", len(cleared), err, f.uncleared(t, m))
	}
	var recorded string
	if err := f.DB.QueryRowContext(f.ctx, `SELECT before_state FROM admin_audit WHERE id = $1 AND principal = 'user:u1'`, record.ID).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	for _, s := range cleared {
		if !strings.Contains(recorded, s.Hash) {
			t.Fatalf("the record misses the source %s: %s", s.Hash, recorded)
		}
	}
	if !strings.Contains(recorded, "https://a.example") {
		t.Fatalf("the record does not name the page: %s", recorded)
	}
	f.move(t, before.ID, persistence.TaskStatusCompleted)
	if got := f.tainted(t, f.turnTask(t, m).ID); len(got) != 0 {
		t.Fatalf("a task after the clear inherited %v", got)
	}
	if got := f.tainted(t, task.ID); len(got) != 1 {
		t.Fatalf("the clear changed a task that exists: %v", got)
	}
	f.read(t, m, page)
	if got := f.tainted(t, f.turnTask(t, m).ID); len(got) != 1 {
		t.Fatalf("the same page read after the clear: %v", got)
	}

	// A turn that lost the mission stores no source.
	if _, err := f.Missions.Pause(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	err = f.Missions.Append(f.ctx, m.ID, m.TurnNo, []persistence.MissionMessage{{Kind: persistence.MissionMessageTool, Content: "x",
		CreatedAt: f.now, Sources: []persistence.MissionSource{missionSource("fenced", taintlineage.SeverityHigh)}}}, nil)
	if !errors.Is(err, persistence.ErrMissionFenced) || f.uncleared(t, m) != 1 {
		t.Fatalf("a fenced turn stored a source (%v)", err)
	}
}

func missionTreeSources(t *testing.T, f *missionFixture) {
	f.mission(t)
	m := f.claim(t, f.now)
	f.read(t, m, missionSource("inherited", taintlineage.SeverityHigh))
	top := f.turnTask(t, m)
	child := f.create(t, f.newTask("", top.ID))
	next := f.newTask("", top.ID)
	next.CreationSource = persistence.TaskCreationSourceCheckpoint
	f.create(t, next)
	other := f.create(t, f.newTask("", ""))
	for task, ref := range map[*persistence.Task]string{child: "child", next: "continuation", other: "other"} {
		src := missionSource(ref, taintlineage.SeverityUnknown)
		if err := f.Steps.Record(f.ctx, &persistence.ExecutionStepOutcome{ID: persistence.GenerateID("so"), ProjectID: f.project,
			TaskID: task.ID, ExecutionID: persistence.GenerateID("exec"), StepID: "s1", Outcome: "success", RecordedAt: f.now,
			UntrustedContentUsed: true, UntrustedSources: src.Sources}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"child=unknown", "continuation=unknown", "inherited=high"}
	for _, id := range []string{top.ID, child.ID, next.ID} {
		rows, err := f.Missions.TaskTreeSources(f.ctx, f.project, []string{id})
		if err != nil || !slices.Equal(refs(rows), want) {
			t.Fatalf("the tree of %s brings %v (%v), want %v", id, refs(rows), err, want)
		}
	}
	// What a caller takes over from a called task: that task and below, not its
	// siblings (GitHub #1308; missions design 10.20, 6).
	for id, want := range map[string][]string{top.ID: want, child.ID: {"child=unknown"}, "task_none": {}} {
		if rows, err := f.Missions.SourcesBelow(f.ctx, id); err != nil || !slices.Equal(refs(rows), want) {
			t.Fatalf("below %s: %v (%v), want %v", id, refs(rows), err, want)
		}
	}
	for range 2 { // a resume that runs again adds nothing twice
		if err := f.Missions.InheritSources(f.ctx, other.ID, []persistence.MissionSource{missionSource("taken over", taintlineage.SeverityHigh)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.tainted(t, other.ID); !slices.Equal(got, []string{"other=unknown", "taken over=high"}) {
		t.Fatalf("after taking over: %v", got)
	}
	for what, got := range map[string]func() ([]persistence.TaintedStepRow, error){
		"no task": func() ([]persistence.TaintedStepRow, error) { return f.Missions.TaskTreeSources(f.ctx, f.project, nil) },
		"an unknown task": func() ([]persistence.TaintedStepRow, error) {
			return f.Missions.TaskTreeSources(f.ctx, f.project, []string{"task_none"})
		},
		"another project's": func() ([]persistence.TaintedStepRow, error) {
			return f.Missions.TaskTreeSources(f.ctx, "p1230-x", []string{other.ID})
		},
	} {
		if rows, err := got(); err != nil || len(rows) != 0 {
			t.Errorf("%s brings %v (%v)", what, refs(rows), err)
		}
	}
}

// What a task takes over from the tasks below it, and their texts (GitHub #1311;
// taint-lineage design 20.3).
func subtaskSources(t *testing.T, f *missionFixture) {
	observed, texts := persistence.NewObservedSources(f.DB), persistence.NewWriteJudgments(f.DB)
	below := func(parent, name string, change func(*persistence.Task)) *persistence.Task {
		task := f.newTask("", parent)
		if change != nil {
			change(task)
		}
		f.create(t, task)
		src := missionSource(name, taintlineage.SeverityHigh)
		if err := observed.Add(f.ctx, task.ID, src.Hash, src.Sources); err != nil {
			t.Fatal(err)
		}
		if err := texts.AddText(f.ctx, persistence.OutsideText{TaskID: task.ID, Source: name, Body: "text of " + name}); err != nil {
			t.Fatal(err)
		}
		return task
	}
	top := below("", "own", nil)
	child := below(top.ID, "child", nil)
	below(child.ID, "grandchild", nil)
	below(top.ID, "fork", func(task *persistence.Task) { task.CreationSource = persistence.TaskCreationSourceFork })
	below(top.ID, "spawned", func(task *persistence.Task) { task.GoalOrigin = persistence.TaskGoalOriginSpawnProject })
	taken := missionSource("taken", taintlineage.SeverityUnknown)
	if err := f.Missions.InheritSources(f.ctx, child.ID, []persistence.MissionSource{taken}); err != nil {
		t.Fatal(err)
	}
	if err := f.Steps.Record(f.ctx, &persistence.ExecutionStepOutcome{ID: persistence.GenerateID("so"), ProjectID: f.project,
		TaskID: child.ID, ExecutionID: persistence.GenerateID("exec"), StepID: "s1", Outcome: "success", RecordedAt: f.now,
		UntrustedContentUsed: true, UntrustedSources: missionSource("step", taintlineage.SeverityHigh).Sources}); err != nil {
		t.Fatal(err)
	}

	rows, err := f.Missions.SubtaskSources(f.ctx, top.ID)
	if want := []string{"child=high", "grandchild=high", "step=high", "taken=unknown"}; err != nil || !slices.Equal(refs(rows), want) {
		t.Fatalf("below the task: %v (%v), want %v", refs(rows), err, want)
	}

	// A fork holds the copies itself; the judge asks for it and its origin.
	fork := f.newTask("", top.ID)
	fork.CreationSource = persistence.TaskCreationSourceFork
	f.create(t, fork)
	if err := f.Missions.InheritSources(f.ctx, fork.ID, []persistence.MissionSource{taken}); err != nil {
		t.Fatal(err)
	}
	got, err := texts.TextsBelow(f.ctx, []string{fork.ID, top.ID})
	if err != nil || !slices.ContainsFunc(got, func(row persistence.OutsideText) bool { return row.Source == "grandchild" }) {
		t.Fatalf("a fork and its origin get %v (%v)", got, err)
	}
	if got := f.textsBelow(t, top.ID); len(got) != 0 {
		t.Fatalf("texts of subtasks whose sources were not taken over: %v", got)
	}
	if err := f.Missions.InheritSources(f.ctx, top.ID, []persistence.MissionSource{taken}); err != nil {
		t.Fatal(err)
	}
	// More than was taken over: whoever reads them takes the sources it needs.
	if got := f.textsBelow(t, top.ID); !slices.Contains(got, "child") || !slices.Contains(got, "grandchild") || slices.Contains(got, "own") {
		t.Fatalf("texts below: %v", got)
	}
	if got, err := texts.TextsBelow(f.ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("no task: %v (%v)", got, err)
	}

	m := f.mission(t)
	of := f.create(t, f.newTask(m.ID, ""))
	below(of.ID, "in a mission", nil)
	if err := f.Missions.InheritSources(f.ctx, of.ID, []persistence.MissionSource{taken}); err != nil {
		t.Fatal(err)
	}
	if got := f.textsBelow(t, of.ID); len(got) != 0 {
		t.Fatalf("a mission's task got %v", got)
	}
}

// textsBelow is the sources whose texts a task gets from the tasks below it.
func (f *missionFixture) textsBelow(t *testing.T, id string) []string {
	t.Helper()
	texts := persistence.NewWriteJudgments(f.DB)
	got, err := texts.TextsBelow(f.ctx, []string{id, "task_none"})
	if err != nil {
		t.Fatal(err)
	}
	hashes, err := texts.TextHashesBelow(f.ctx, []string{id, "task_none"})
	if err != nil || len(hashes) != len(got) {
		t.Fatalf("%d texts and %d hashes (%v)", len(got), len(hashes), err)
	}
	out := []string{}
	for i, row := range got {
		if row.Body != "text of "+row.Source || hashes[i].Body != "" || hashes[i].Hash() != row.Hash() {
			t.Fatalf("read back as %+v and %+v", row, hashes[i])
		}
		out = append(out, row.Source)
	}
	slices.Sort(out)
	return out
}

// What a task has read during a running step (GitHub #1289; taint-lineage
// design 17.3): stored once, for that task alone, and unseen by the
// change-request gate, which reads TaintedStepsForTasks.
func observedSources(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	repo := persistence.NewObservedSources(f.DB)
	a, b := f.create(t, f.newTask(m.ID, "")), f.create(t, f.newTask(m.ID, ""))
	src := missionSource("https://a.example", taintlineage.SeverityHigh)
	for range 2 {
		if err := repo.Add(f.ctx, a.ID, src.Hash, src.Sources); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := repo.ForTask(f.ctx, a.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("one page read twice: %d rows, %v", len(rows), err)
	}
	if st := taintlineage.StepTaintFromBlob(rows[0], false); !st.RequiresReview || st.Ungradable || st.Sources[0].Ref != "https://a.example" {
		t.Fatalf("read back as %+v", st)
	}
	if rows, err := repo.ForTask(f.ctx, b.ID); err != nil || len(rows) != 0 {
		t.Fatalf("another task sees %d rows, %v", len(rows), err)
	}
	if got := f.tainted(t, a.ID); len(got) != 0 {
		t.Fatalf("the change-request gate sees %v", got)
	}
}

// Mode enforce stores the hash of a text without the text (GitHub #1292;
// taint-lineage design 19.3).
func hashOnlyTexts(t *testing.T, f *missionFixture) {
	repo, b := persistence.NewWriteJudgments(f.DB), f.create(t, f.newTask("", ""))
	bare := persistence.OutsideText{TaskID: b.ID, Source: "s", Body: "secret page"}
	for range 2 {
		if err := repo.AddText(f.ctx, bare.WithoutBody()); err != nil {
			t.Fatal(err)
		}
	}
	for name, read := range map[string]func(context.Context, []string) ([]persistence.OutsideText, error){"hashes": repo.TextHashes, "texts": repo.Texts} {
		rows, err := read(f.ctx, []string{b.ID})
		if err != nil || len(rows) != 1 || rows[0].Hash() != bare.Hash() || rows[0].Source != "s" || !rows[0].Cut || rows[0].Body != "" {
			t.Errorf("%s: %+v, %v; want the hash %s", name, rows, err, bare.Hash())
		}
	}
	// A stored text has the same hash, and TextHashes leaves the text out.
	if err := repo.AddText(f.ctx, persistence.OutsideText{TaskID: b.ID, Source: "s", Body: "other"}); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.TextHashes(f.ctx, []string{b.ID})
	if err != nil || len(rows) != 2 || rows[0].Body+rows[1].Body != "" {
		t.Errorf("the hashes: %+v, %v", rows, err)
	}
}

// What mode judge stores (GitHub #1288; taint-lineage design 18.2, 18.3).
func writeJudgments(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	repo := persistence.NewWriteJudgments(f.DB)
	a, b := f.create(t, f.newTask(m.ID, "")), f.create(t, f.newTask("", ""))
	for _, text := range []persistence.OutsideText{
		{TaskID: a.ID, Source: "s", Body: "one"}, {TaskID: a.ID, Source: "s", Body: "one"},
		{TaskID: a.ID, Source: "s", Body: "two\x00\xff"}, {TaskID: a.ID, Source: "s", Body: "one", Cut: true},
		{TaskID: b.ID, Source: "s", Body: "other"},
	} {
		if err := repo.AddText(f.ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	own, err := repo.Texts(f.ctx, []string{a.ID})
	if err != nil || len(own) != 3 {
		t.Fatalf("a source with three answers: %+v, %v", own, err)
	}
	if both, err := repo.Texts(f.ctx, []string{a.ID, b.ID}); err != nil || len(both) != 4 {
		t.Fatalf("two tasks: %d, %v", len(both), err)
	}
	if none, err := repo.Texts(f.ctx, nil); err != nil || len(none) != 0 {
		t.Fatalf("no tasks: %d, %v", len(none), err)
	}
	if of, err := repo.MissionTexts(f.ctx, m.ID); err != nil || len(of) != 3 {
		t.Fatalf("the mission's: %d, %v", len(of), err)
	}

	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"wjd_2_" + a.ID, "wjd_1_" + a.ID} {
		d := persistence.WriteDecision{ID: id, ProjectID: f.project, TaskID: a.ID, MissionID: m.ID, Surface: "mcp",
			ActionHash: "ah", TextsHash: "th", Action: "x", Model: "m", CreatedAt: at.Add(time.Duration(i) * time.Millisecond)}
		if err := repo.Begin(f.ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	done := persistence.WriteDecision{ID: "wjd_1_" + a.ID, Answer: "deny", Cause: "off_goal", Reason: "no", Model: "m2", Tokens: 7}
	if err := repo.Finish(f.ctx, done); err != nil {
		t.Fatal(err)
	}
	if err := repo.Finish(f.ctx, persistence.WriteDecision{ID: "none"}); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("an unknown decision: %v", err)
	}
	rows, err := repo.ForTask(f.ctx, a.ID)
	if err != nil || len(rows) != 2 || rows[0].Answer != "" || rows[1].Answer != "deny" || rows[1].Tokens != 7 ||
		rows[1].Cause != "off_goal" || rows[1].Model != "m2" || !rows[0].CreatedAt.Equal(at) {
		t.Fatalf("the task's, oldest first: %+v, %v", rows, err)
	}
	last, err := repo.ForMission(f.ctx, m.ID, 1)
	if err != nil || len(last) != 1 || last[0].Answer != "deny" {
		t.Fatalf("the mission's newest: %+v, %v", last, err)
	}
}
