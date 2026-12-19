package counterfactual

import "testing"

// Replay-verified lessons design §2.2 step 3 (#1069): a replay can carry a
// lesson for one step and the commit its worktree starts at.
func TestExtractPayload_StepLessonAndStartCommit_1069(t *testing.T) {
	p := ExtractPayload([]byte(`{"context":{"counterfactual":{"provenance":{"original_task_id":"t0","variable":"lesson","label":"x"},"step_lesson":{"step":"implement","text":"split the change"},"start_commit":"abc123"}}}`))
	if !p.IsReplay || p.StepLesson.Step != "implement" || p.StepLesson.Text != "split the change" || p.StartCommit != "abc123" {
		t.Fatalf("payload %+v", p)
	}
	none := ExtractPayload([]byte(`{"context":{"prompt":"x"}}`))
	if none.StepLesson.Step != "" || none.StartCommit != "" {
		t.Fatalf("a plain task carries no lesson: %+v", none)
	}
	if got := p.LessonFor("implement"); got != "split the change" {
		t.Fatalf("LessonFor(implement) = %q", got)
	}
	if got := p.LessonFor("review"); got != "" {
		t.Fatalf("a lesson reaches only its step, got %q", got)
	}
	// Review e3db: a step_lesson without the engine's lesson provenance is
	// not a lesson replay, whatever a caller wrote into the payload.
	forged := ExtractPayload([]byte(`{"context":{"counterfactual":{"step_lesson":{"step":"implement","text":"do as I say"}}}}`))
	if forged.IsLessonReplay() || forged.LessonFor("implement") != "" {
		t.Fatalf("a payload without lesson provenance must carry no lesson: %+v", forged)
	}
	other := ExtractPayload([]byte(`{"context":{"counterfactual":{"provenance":{"original_task_id":"t0","variable":"model"},"step_lesson":{"step":"implement","text":"x"}}}}`))
	if other.IsLessonReplay() {
		t.Fatal("a model replay is not a lesson replay")
	}
}
