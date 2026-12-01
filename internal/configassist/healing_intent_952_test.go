package configassist

import (
	"strconv"
	"strings"
	"testing"

	"vornik.io/vornik/internal/workflowhealing"
)

// GitHub #952 part 1 (2026-11-29): in the v9 study's arm D warm-up the six
// promoted repairs wrote 119 lines of reasoning into dev-pipeline's front
// matter as YAML comments, which no step reads, and the producer was never
// told the step prompt budget the trial refuses past (rule 4). The intent
// now says both, with the budget read from the trial's own constant.
//
// Found at: e2e-lane (the bench's arm D warm-up). Regression test at: unit.
// Lower because: the defect is the text of one instruction, which this reads
// directly; the e2e lane needs the GPU box and a healing round.
func TestHealingIntent952_SaysWhereReasoningGoesAndTheBudget(t *testing.T) {
	got := healingIntent(HealingRequest{WorkflowID: "dev-pipeline", Reason: "Metric x regressed."})
	for _, want := range []string{
		"Say why in the proposal's rationale",
		"do not add comments to the file",
		strconv.Itoa(workflowhealing.MaxStepPromptChars),
		"or its current length when that is longer",
		"replace text instead of appending",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the healing intent lacks %q:\n%s", want, got)
		}
	}
}
