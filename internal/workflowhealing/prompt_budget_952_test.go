package workflowhealing

// GitHub #952 (found at: e2e-lane, the v9 study's arm D warm-up, 2026-11-27):
// six promoted repairs only ever added text, growing dev-pipeline's implement
// prompt from 1,597 to 7,488 characters and test from 2,072 to 5,758; arm D's
// runs were the longest of the four arms. A candidate's step prompt may be at
// most max(MaxStepPromptChars, the live prompt's length).
// Design: self-healing-workflow-genome-design.md, Amendment 2026-11-28 (#952).

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// withWritePrompt returns the recipe fixture with the write step's prompt set
// to n characters.
func withWritePrompt(n int) string {
	return strings.Replace(recipeWorkflowMD, "### write\n\nWrite the change.\n",
		"### write\n\n"+strings.Repeat("w", n)+"\n", 1)
}

func TestPromptBudget952_GrowingAPromptPastTheCapIsRefused(t *testing.T) {
	res, _ := runWallClockTrial(t, withWritePrompt(4100), liveGenome(t, withWritePrompt(1600)), persistence.HealingTrialModeStatic)
	if res.Verdict != persistence.HealingTrialFailed {
		t.Fatalf("verdict %s, want failed: %v", res.Verdict, res.Scorecard.Reasons)
	}
	if !reasonsMention(res, RefusalCodePromptBudget+": step write: 4100 characters, over 4000") {
		t.Errorf("reasons do not name the step and both numbers: %v", res.Scorecard.Reasons)
	}
}

func TestPromptBudget952_GrowingAPromptUpToTheCapPasses(t *testing.T) {
	res, _ := runWallClockTrial(t, withWritePrompt(3900), liveGenome(t, withWritePrompt(1600)), persistence.HealingTrialModeStatic)
	if reasonsMention(res, RefusalCodePromptBudget) {
		t.Errorf("a 3,900-character prompt was refused: %v", res.Scorecard.Reasons)
	}
}

func TestPromptBudget952_ALongLivePromptMayShrinkButNotGrow(t *testing.T) {
	live := liveGenome(t, withWritePrompt(9000))
	if res, _ := runWallClockTrial(t, withWritePrompt(8000), live, persistence.HealingTrialModeStatic); reasonsMention(res, RefusalCodePromptBudget) {
		t.Errorf("shortening a 9,000-character prompt was refused: %v", res.Scorecard.Reasons)
	}
	res, _ := runWallClockTrial(t, withWritePrompt(9100), live, persistence.HealingTrialModeStatic)
	if !reasonsMention(res, RefusalCodePromptBudget+": step write: 9100 characters, over 9000") {
		t.Errorf("lengthening a 9,000-character prompt was not refused: %v", res.Scorecard.Reasons)
	}
}

func TestPromptBudget952_WithNoLiveWorkflowTheCapApplies(t *testing.T) {
	res, _ := runWallClockTrial(t, withWritePrompt(4100), nil, persistence.HealingTrialModeStatic)
	if !reasonsMention(res, RefusalCodePromptBudget+": step write") {
		t.Errorf("a new 4,100-character prompt was not refused: %v", res.Scorecard.Reasons)
	}
}

func TestPromptBudget952_TheProducerHearsIt(t *testing.T) {
	found := false
	for _, c := range RefusalCodes() {
		found = found || c == RefusalCodePromptBudget
	}
	if !found || !isRefusalReason(refusalReason(RefusalCodePromptBudget, "x")) {
		t.Error("step_prompt_over_budget is not a declared refusal code, so the producer would not hear it")
	}
}

// Review 5ddf: one reason and one count per step over budget, not one per
// trial; a prompt exactly at the cap passes; characters are runes, not bytes.
func TestPromptBudget952_TwoStepsOverAreTwoCounts(t *testing.T) {
	md := strings.Replace(withWritePrompt(4100), "### review\n\nReview the change.\n",
		"### review\n\n"+strings.Repeat("r", 4200)+"\n", 1)
	res, _, counter := runWallClockTrialClass(t, md, liveGenome(t, recipeWorkflowMD), persistence.HealingTrialModeStatic, persistence.HealingCandidateAssistant)
	n := 0
	for _, c := range counter.refusals {
		if strings.HasPrefix(c, RefusalCodePromptBudget+"/") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("counted %d prompt-budget refusals, want 2 (one per step): %v; reasons %v", n, counter.refusals, res.Scorecard.Reasons)
	}
}

func TestPromptBudget952_ExactlyTheCapPasses(t *testing.T) {
	res, _ := runWallClockTrial(t, withWritePrompt(MaxStepPromptChars), liveGenome(t, recipeWorkflowMD), persistence.HealingTrialModeStatic)
	if reasonsMention(res, RefusalCodePromptBudget) {
		t.Errorf("a prompt of exactly %d characters was refused: %v", MaxStepPromptChars, res.Scorecard.Reasons)
	}
}

func TestPromptBudget952_CharactersAreNotBytes(t *testing.T) {
	// 3,000 two-byte characters: 6,000 bytes, 3,000 characters.
	md := strings.Replace(recipeWorkflowMD, "### write\n\nWrite the change.\n", "### write\n\n"+strings.Repeat("ř", 3000)+"\n", 1)
	res, _ := runWallClockTrial(t, md, liveGenome(t, recipeWorkflowMD), persistence.HealingTrialModeStatic)
	if reasonsMention(res, RefusalCodePromptBudget) {
		t.Errorf("3,000 non-ASCII characters were counted as over the cap: %v", res.Scorecard.Reasons)
	}
}
