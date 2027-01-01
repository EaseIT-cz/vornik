package repotest

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunInstinctReplaySuite is the backend-agnostic contract for replay-verified
// lessons (#1069 §2.1, §2.2 step 6): an execution's starting commit is
// recorded and read back; one judgment per lesson; Admitted lists only a
// project's admitted lessons.
func RunInstinctReplaySuite(t *testing.T, replays persistence.InstinctReplayRepository, tasks persistence.TaskRepository, executions persistence.ExecutionRepository) {
	t.Helper()
	ctx := context.Background()
	wf := "wf"
	now := time.Now().UTC()
	if err := tasks.Create(ctx, &persistence.Task{ID: "t-1069", ProjectID: "p-1069", WorkflowID: &wf,
		Status: persistence.TaskStatusCompleted, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if err := executions.Create(ctx, &persistence.Execution{ID: "e-1069", TaskID: "t-1069", ProjectID: "p-1069",
		WorkflowID: "wf", WorkflowRevision: "r1", Status: persistence.ExecutionStatusRunning}); err != nil {
		t.Fatalf("create execution: %v", err)
	}
	runBaseCommitContract(t, replays, executions)
	runJudgmentContract(t, replays, now)
}

// runBaseCommitContract: an execution's starting commit is recorded and read
// back; an unknown execution reads as "".
func runBaseCommitContract(t *testing.T, replays persistence.InstinctReplayRepository, executions persistence.ExecutionRepository) {
	t.Helper()
	ctx := context.Background()
	setter, ok := executions.(persistence.ExecutionBaseCommitSetter)
	if !ok {
		t.Fatal("the execution repository must implement ExecutionBaseCommitSetter")
	}
	if got, err := replays.BaseCommit(ctx, "e-1069"); err != nil || got != "" {
		t.Fatalf("before recording: %q %v", got, err)
	}
	if err := setter.SetBaseCommit(ctx, "e-1069", "abc123"); err != nil {
		t.Fatal(err)
	}
	if got, err := replays.BaseCommit(ctx, "e-1069"); err != nil || got != "abc123" {
		t.Fatalf("after recording: %q %v", got, err)
	}
	if got, err := replays.BaseCommit(ctx, "missing"); err != nil || got != "" {
		t.Fatalf("an unknown execution: %q %v", got, err)
	}

}

// runJudgmentContract: claims are exclusive, runs and decisions persist,
// pending judgments list and count as judged, Admitted lists only admitted.
func runJudgmentContract(t *testing.T, replays persistence.InstinctReplayRepository, now time.Time) {
	t.Helper()
	ctx := context.Background()
	runs := []persistence.InstinctReplayRun{{Arm: "lesson", TaskID: "r1", Passed: true}, {Arm: "placebo", TaskID: "r3", Reason: "visible_failed"}}
	held := map[string]*persistence.InstinctReplay{}
	claim := func(id, project string) bool {
		j := &persistence.InstinctReplay{InstinctID: id, ProjectID: project,
			SourceTaskID: "t-1069", SourceExecutionID: "e-1069", SourceStepID: "implement", BaseCommit: "abc123"}
		ok, err := replays.Claim(ctx, j)
		if ok {
			held[id] = j
		} else if !j.ClaimedAt.IsZero() {
			t.Fatalf("a refused claim of %s set a claim time", id)
		}
		if err != nil {
			t.Fatalf("claim %s: %v", id, err)
		}
		return ok
	}
	for _, id := range []string{"i-admit", "i-reject"} {
		if !claim(id, "p-1069") {
			t.Fatalf("the first claim of %s must succeed", id)
		}
	}
	if !claim("i-other", "p-other") {
		t.Fatal("claim i-other")
	}
	// Review eba3: a second claim, by this daemon or another, is refused.
	if claim("i-admit", "p-1069") {
		t.Fatal("a second claim of one lesson must be refused")
	}
	if got, err := replays.Judged(ctx, "i-admit"); err != nil || !got {
		t.Fatalf("a pending judgment counts as judged: %v %v", got, err)
	}
	held["i-admit"].Runs = runs[:1]
	for range 2 { // the renewed claim is still held
		if err := replays.SaveRuns(ctx, held["i-admit"]); err != nil {
			t.Fatal(err)
		}
	}
	runPendingContract(t, replays, held)
	runFinishContract(t, replays, held, runs, now)
}

// runPendingContract: pending judgments list only once abandoned, keep their
// saved runs, and are reclaimed by one daemon only.
func runPendingContract(t *testing.T, replays persistence.InstinctReplayRepository, held map[string]*persistence.InstinctReplay) {
	t.Helper()
	ctx := context.Background()
	// A fresh claim is live, not abandoned: listed only once its claim is
	// older than the cutoff (review 199b).
	if live, err := replays.Pending(ctx, "p-1069", time.Now().Add(-time.Hour)); err != nil || len(live) != 0 {
		t.Fatalf("fresh claims listed as abandoned: %d %v", len(live), err)
	}
	pend, err := replays.Pending(ctx, "p-1069", time.Now().Add(time.Minute))
	if err != nil || len(pend) != 2 {
		t.Fatalf("Pending(p-1069) = %d %v", len(pend), err)
	}
	// Reclaim: refused while the claim is live; of two takeovers of an
	// abandoned claim, only the first wins.
	if ok, err := replays.Reclaim(ctx, held["i-reject"], time.Now().Add(-time.Hour)); err != nil || ok {
		t.Fatalf("a live claim was reclaimed: %v %v", ok, err)
	}
	before := time.Now()
	lost := *held["i-reject"]
	if ok, err := replays.Reclaim(ctx, held["i-reject"], time.Now().Add(time.Minute)); err != nil || !ok {
		t.Fatalf("an abandoned claim could not be reclaimed: %v %v", ok, err)
	}
	if ok, err := replays.Reclaim(ctx, held["i-reject"], before.Add(-time.Millisecond)); err != nil || ok {
		t.Fatalf("a second daemon took over a judgment just reclaimed: %v %v", ok, err)
	}
	// GitHub #1173: the daemon that lost the claim writes neither runs nor a
	// decision.
	lost.Decision, lost.DecidedAt = persistence.InstinctReplayAdmitted, time.Now()
	if err := replays.SaveRuns(ctx, &lost); !errors.Is(err, persistence.ErrInstinctReplayClaimLost) {
		t.Fatalf("SaveRuns under a lost claim: %v", err)
	}
	if err := replays.Finish(ctx, &lost); !errors.Is(err, persistence.ErrInstinctReplayClaimLost) {
		t.Fatalf("Finish under a lost claim: %v", err)
	}
	for _, j := range pend {
		if j.InstinctID == "i-admit" && (len(j.Runs) != 1 || j.Runs[0].TaskID != "r1" || j.BaseCommit != "abc123" || j.SourceStepID != "implement" || j.SourceTaskID != "t-1069") {
			t.Fatalf("pending i-admit: %+v", j)
		}
	}
	if adm, _ := replays.Admitted(ctx, "p-1069"); len(adm) != 0 {
		t.Fatalf("a pending judgment is not admitted: %v", adm)
	}
}

// runFinishContract: a pending judgment is finished once; Judged and
// Admitted report the decisions.
func runFinishContract(t *testing.T, replays persistence.InstinctReplayRepository, held map[string]*persistence.InstinctReplay, runs []persistence.InstinctReplayRun, now time.Time) {
	t.Helper()
	ctx := context.Background()
	for id, d := range map[string]string{"i-admit": persistence.InstinctReplayAdmitted, "i-reject": persistence.InstinctReplayRejected, "i-other": persistence.InstinctReplayAdmitted} {
		j := held[id]
		j.Runs, j.Decision, j.DecidedAt = runs, d, now
		if err := replays.Finish(ctx, j); err != nil {
			t.Fatalf("finish %s: %v", id, err)
		}
	}
	if err := replays.Finish(ctx, held["i-admit"]); err == nil {
		t.Fatal("a decided judgment cannot be finished again")
	}
	if pend, _ := replays.Pending(ctx, "p-1069", time.Now().Add(time.Minute)); len(pend) != 0 {
		t.Fatalf("nothing pending after finishing: %d", len(pend))
	}
	for id, want := range map[string]bool{"i-admit": true, "i-reject": true, "i-never": false} {
		if got, err := replays.Judged(ctx, id); err != nil || got != want {
			t.Fatalf("Judged(%s) = %v %v, want %v", id, got, err, want)
		}
	}
	adm, err := replays.Admitted(ctx, "p-1069")
	if err != nil || len(adm) != 1 || !adm["i-admit"] {
		t.Fatalf("Admitted(p-1069) = %v %v", adm, err)
	}
}
