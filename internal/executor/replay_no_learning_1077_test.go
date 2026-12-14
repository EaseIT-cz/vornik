package executor

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1077 (autonomy black box design, amendment 2026-12-11): a replay
// teaches nothing. No instinct application is recorded for a replay at any
// of the three sites; an ordinary task records as before.

func TestReplayRecordsNoBudgetApplication_1077(t *testing.T) {
	for _, tc := range []struct {
		task *persistence.Task
		want int
	}{{replayTask("r1"), 0}, {plainTask("p1"), 1}} {
		repo := &stubInstinctRepo{}
		e := &Executor{instinctRepo: repo, logger: zerolog.Nop()}
		e.recordLearnedBudgetApplication(context.Background(), tc.task, &persistence.Execution{ID: "x"}, "s", "inst")
		if len(repo.applications) != tc.want {
			t.Errorf("%s: %d applications, want %d", tc.task.ID, len(repo.applications), tc.want)
		}
	}
}

// The remediation is still shown to a replay's lead, so the replay stays
// faithful to the original run; only the record is skipped.
func TestReplayRecordsNoRecoveryApplication_1077(t *testing.T) {
	for _, tc := range []struct {
		task *persistence.Task
		want int
	}{{replayTask("r2"), 0}, {plainTask("p2"), 1}} {
		repo := &stubInstinctRepo{rows: []*persistence.Instinct{
			activeRecoveryInstinct(t, "hi", "scout", "Timeout", "retrying resolved the Timeout failure", 0.95)}}
		e := &Executor{instinctRepo: repo, instinctPlaybooks: true, logger: zerolog.Nop(),
			outcomeRepo: &stubOutcomeRepo{rows: []*persistence.ExecutionStepOutcome{{ErrorClass: "Timeout", Role: "scout"}}}}
		rc := &RecoveryContext{FailedStep: "research", FailureClass: "agent_error"}
		e.attachLearnedRemediations(context.Background(), tc.task, &persistence.Execution{ID: "x"}, rc)
		if len(rc.LearnedRemediations) != 1 {
			t.Errorf("%s: %d remediations shown, want 1", tc.task.ID, len(rc.LearnedRemediations))
		}
		if len(repo.applications) != tc.want {
			t.Errorf("%s: %d applications, want %d", tc.task.ID, len(repo.applications), tc.want)
		}
	}
}

// Retry exploration is an experiment whose rule is that an unrecorded lesson
// is shown to no one (review 6aa5), so a replay gets neither.
func TestReplayGetsNoRetryExploration_1077(t *testing.T) {
	repo := &stubInstinctRepo{rows: []*persistence.Instinct{
		exploreLessonRow("want", "reviewer", "verify_claims_failed", "Only cite commit hashes you retrieved", persistence.InstinctStatusCandidate, 0.21, true)}}
	e := newExploreExecutor(repo, true)
	shown, _ := execIDsForArms(t, "review_shape_retry")
	block := e.exploreLesson(context.Background(), replayTask("r3"), &persistence.Execution{ID: shown, WorkflowID: "dev"},
		"shape_retry", "review_shape_retry", "verify_claims_failed", "reviewer")
	if block != "" || len(repo.applications) != 0 {
		t.Fatalf("a replay: block %q, %d applications; want neither", block, len(repo.applications))
	}
	block = e.exploreLesson(context.Background(), plainTask("p3"), &persistence.Execution{ID: shown, WorkflowID: "dev"},
		"shape_retry", "review_shape_retry", "verify_claims_failed", "reviewer")
	if block == "" || len(repo.applications) != 1 {
		t.Fatalf("an ordinary task: block %q, %d applications; want the lesson, recorded", block, len(repo.applications))
	}
}

// Skill distillation already refuses a replay root; pinned here.
func TestDistillRefusesAReplayRoot_1077(t *testing.T) {
	if got := (&Executor{}).distillGoalOriginRefusal(replayTask("r4")); got != "goal_third_party" {
		t.Fatalf("distillGoalOriginRefusal(replay) = %q, want goal_third_party", got)
	}
}
