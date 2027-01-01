package api

import (
	"fmt"
	"strings"
)

// WriteJudgeState is what the projects in taint-lineage mode judge are set to
// (GitHub #1288).
type WriteJudgeState struct {
	Projects int      // in mode judge
	Problems []string // why a project's judge cannot decide
}

// SetWriteJudge wires the source of the write_judge check.
func (h *DoctorHandlers) SetWriteJudge(fn func() WriteJudgeState) {
	if h != nil {
		h.writeJudge = fn
	}
}

func (h *DoctorHandlers) checkWriteJudge() DoctorCheck {
	const name = "write_judge"
	if h == nil || h.writeJudge == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "the write judge is not wired"}
	}
	st := h.writeJudge()
	switch {
	case len(st.Problems) > 0:
		return DoctorCheck{Name: name, Status: "WARNING", Message: "held writes wait for a person, or are refused, although the mode is judge: " +
			strings.Join(st.Problems, "; ") + ". Set taint_lineage.judge_model to a model of another family than the models that do the work."}
	case st.Projects == 0:
		// doctor-vacuous: every project was examined and none is in mode judge.
		return DoctorCheck{Name: name, Status: "OK", Message: "nothing to check: no project is in taint-lineage mode judge"}
	}
	return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%d projects have a judge of another model family", st.Projects)}
}
