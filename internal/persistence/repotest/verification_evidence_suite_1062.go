package repotest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// VerificationEvidenceSeeder writes the rows ListTaskVerdicts reads, on one
// driver. workflowID "" stores NULL on the task.
type VerificationEvidenceSeeder interface {
	SeedTask(ctx context.Context, id, projectID, workflowID string, at time.Time) error
	SeedExecution(ctx context.Context, id, taskID, projectID, workflowID string, at time.Time) error
	SeedJudgeVerdict(ctx context.Context, id, taskID, projectID, role, verdict string, at time.Time) error
	SeedTestVerdict(ctx context.Context, id, executionID, taskID, projectID, workflowID, verdict string, at time.Time) error
	SeedRating(ctx context.Context, executionID, raterID, verdict string, created, updated time.Time) error
}

// RunVerificationEvidenceSuite is the shared contract for
// persistence.VerificationEvidenceRepository (GitHub #1062, slice 1 of the
// verified-outcome learning design). Every case uses its own project, with
// ids unique to the run, because the Postgres integration database persists
// between runs.
func RunVerificationEvidenceSuite(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	t.Helper()
	t.Run("Judge_row_maps_through_the_tasks_workflow_one_row_per_task", func(t *testing.T) { verifJudge(t, repo, seed) })
	t.Run("A_task_with_no_workflow_reads_an_empty_workflow", func(t *testing.T) { verifNoWorkflow(t, repo, seed) })
	t.Run("The_testers_last_verdict_wins_and_is_mapped", func(t *testing.T) { verifTester(t, repo, seed) })
	t.Run("A_same_instant_tester_tie_resolves_by_id", func(t *testing.T) { verifTesterTie(t, repo, seed) })
	t.Run("The_latest_rating_across_executions_wins_and_is_mapped", func(t *testing.T) { verifRating(t, repo, seed) })
	t.Run("Two_raters_at_the_same_instant_resolve_by_rater_id", func(t *testing.T) { verifRatingTie(t, repo, seed) })
	t.Run("Verdicts_before_since_are_left_out_and_the_edge_is_kept", func(t *testing.T) { verifSince(t, repo, seed) })
}

func verifRun(t *testing.T) (ctx context.Context, project string, base time.Time) {
	t.Helper()
	// Second-resolution base, so both drivers round-trip it exactly.
	return context.Background(), fmt.Sprintf("p1062-%d", time.Now().UnixNano()), time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
}

func verifList(t *testing.T, repo persistence.VerificationEvidenceRepository, project string, since time.Time) map[string]persistence.TaskVerdict {
	t.Helper()
	rows, err := repo.ListTaskVerdicts(context.Background(), since)
	if err != nil {
		t.Fatalf("ListTaskVerdicts: %v", err)
	}
	out := map[string]persistence.TaskVerdict{}
	for _, r := range rows {
		if r.ProjectID != project {
			continue
		}
		k := r.Source + "|" + r.TaskID
		if _, dup := out[k]; dup {
			t.Fatalf("two rows for %s", k)
		}
		out[k] = r
	}
	return out
}

func verifMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func verifJudge(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	ctx, p, base := verifRun(t)
	task := p + "-t1"
	verifMust(t, seed.SeedTask(ctx, task, p, "wf-a", base))
	verifMust(t, seed.SeedJudgeVerdict(ctx, p+"-j1", task, p, "judge", "fail", base.Add(time.Minute)))
	// A row with another role is not the judge's verdict. It sits on its own
	// task: SQLite makes task_judge_verdicts.task_id UNIQUE and Postgres
	// guards it in Record, so two rows for one task cannot be seeded on both.
	other := p + "-t2"
	verifMust(t, seed.SeedTask(ctx, other, p, "wf-a", base))
	verifMust(t, seed.SeedJudgeVerdict(ctx, p+"-j2", other, p, "critic", "pass", base.Add(2*time.Minute)))
	got := verifList(t, repo, p, base.Add(-time.Minute))
	v, ok := got[persistence.TaskVerdictSourceJudge+"|"+task]
	if !ok || len(got) != 1 {
		t.Fatalf("want exactly the judge row, got %+v", got)
	}
	if v.WorkflowID != "wf-a" || v.Verdict != persistence.TaskVerdictFail || !v.RecordedAt.Equal(base.Add(time.Minute)) {
		t.Fatalf("judge row = %+v", v)
	}
}

func verifNoWorkflow(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	ctx, p, base := verifRun(t)
	task := p + "-t1"
	verifMust(t, seed.SeedTask(ctx, task, p, "", base))
	verifMust(t, seed.SeedJudgeVerdict(ctx, p+"-j1", task, p, "judge", "abstain", base))
	v := verifList(t, repo, p, base.Add(-time.Minute))[persistence.TaskVerdictSourceJudge+"|"+task]
	if v.TaskID != task || v.WorkflowID != "" || v.Verdict != persistence.TaskVerdictAbstain {
		t.Fatalf("want an empty workflow and abstain, got %+v", v)
	}
}

func verifTester(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	ctx, p, base := verifRun(t)
	task, e1, e2 := p+"-t1", p+"-e1", p+"-e2"
	verifMust(t, seed.SeedTask(ctx, task, p, "wf-t", base))
	verifMust(t, seed.SeedExecution(ctx, e1, task, p, "wf-t", base))
	verifMust(t, seed.SeedExecution(ctx, e2, task, p, "wf-t", base))
	verifMust(t, seed.SeedTestVerdict(ctx, p+"-o1", e1, task, p, "wf-t", "passed", base.Add(time.Minute)))
	verifMust(t, seed.SeedTestVerdict(ctx, p+"-o2", e2, task, p, "wf-t", "failed", base.Add(3*time.Minute)))
	verifMust(t, seed.SeedTestVerdict(ctx, p+"-o3", e1, task, p, "wf-t", "passed", base.Add(2*time.Minute)))
	v := verifList(t, repo, p, base.Add(-time.Minute))[persistence.TaskVerdictSourceTester+"|"+task]
	if v.Verdict != persistence.TaskVerdictFail || v.WorkflowID != "wf-t" || !v.RecordedAt.Equal(base.Add(3*time.Minute)) {
		t.Fatalf("want the last verdict (failed -> fail at +3m), got %+v", v)
	}
}

func verifRating(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	ctx, p, base := verifRun(t)
	task, e1, e2 := p+"-t1", p+"-e1", p+"-e2"
	verifMust(t, seed.SeedTask(ctx, task, p, "wf-r", base))
	verifMust(t, seed.SeedExecution(ctx, e1, task, p, "wf-r", base))
	verifMust(t, seed.SeedExecution(ctx, e2, task, p, "wf-r", base))
	// Alice rated first and edited her rating last; Bob rated after her and
	// never edited. The latest by updated_at is Alice's edit, although Bob's
	// rating was created later.
	verifMust(t, seed.SeedRating(ctx, e1, "alice", "up", base, base.Add(3*time.Minute)))
	verifMust(t, seed.SeedRating(ctx, e2, "bob", "down", base.Add(time.Minute), base.Add(2*time.Minute)))
	v := verifList(t, repo, p, base.Add(-time.Minute))[persistence.TaskVerdictSourceRating+"|"+task]
	if v.Verdict != persistence.TaskVerdictPass || v.WorkflowID != "wf-r" || !v.RecordedAt.Equal(base.Add(3*time.Minute)) {
		t.Fatalf("want alice's edited up -> pass at +3m, got %+v", v)
	}
}

func verifRatingTie(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	ctx, p, base := verifRun(t)
	task, e1 := p+"-t1", p+"-e1"
	verifMust(t, seed.SeedTask(ctx, task, p, "wf-r", base))
	verifMust(t, seed.SeedExecution(ctx, e1, task, p, "wf-r", base))
	verifMust(t, seed.SeedRating(ctx, e1, "zed", "down", base, base))
	verifMust(t, seed.SeedRating(ctx, e1, "amy", "up", base, base))
	v := verifList(t, repo, p, base.Add(-time.Minute))[persistence.TaskVerdictSourceRating+"|"+task]
	if v.Verdict != persistence.TaskVerdictPass {
		t.Fatalf("a same-instant tie resolves to the lowest rater_id (amy, up), got %+v", v)
	}
}

func verifSince(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	ctx, p, base := verifRun(t)
	old, edge := p+"-old", p+"-edge"
	verifMust(t, seed.SeedTask(ctx, old, p, "wf-s", base))
	verifMust(t, seed.SeedTask(ctx, edge, p, "wf-s", base))
	since := base.Add(10 * time.Minute)
	verifMust(t, seed.SeedJudgeVerdict(ctx, p+"-j-old", old, p, "judge", "pass", since.Add(-time.Second)))
	verifMust(t, seed.SeedJudgeVerdict(ctx, p+"-j-edge", edge, p, "judge", "pass", since))
	got := verifList(t, repo, p, since)
	if _, ok := got[persistence.TaskVerdictSourceJudge+"|"+old]; ok {
		t.Fatalf("a verdict before since is left out: %+v", got)
	}
	if _, ok := got[persistence.TaskVerdictSourceJudge+"|"+edge]; !ok {
		t.Fatalf("a verdict at since is kept: %+v", got)
	}
}

func verifTesterTie(t *testing.T, repo persistence.VerificationEvidenceRepository, seed VerificationEvidenceSeeder) {
	ctx, p, base := verifRun(t)
	task, e1 := p+"-t1", p+"-e1"
	verifMust(t, seed.SeedTask(ctx, task, p, "wf-t", base))
	verifMust(t, seed.SeedExecution(ctx, e1, task, p, "wf-t", base))
	// Same instant: the higher id wins (recorded_at DESC, then id DESC).
	verifMust(t, seed.SeedTestVerdict(ctx, p+"-o-a", e1, task, p, "wf-t", "passed", base))
	verifMust(t, seed.SeedTestVerdict(ctx, p+"-o-b", e1, task, p, "wf-t", "failed", base))
	v := verifList(t, repo, p, base.Add(-time.Minute))[persistence.TaskVerdictSourceTester+"|"+task]
	if v.Verdict != persistence.TaskVerdictFail {
		t.Fatalf("a same-instant tie resolves to the higher id (-o-b, failed), got %+v", v)
	}
}
