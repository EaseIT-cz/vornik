package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/writejudge"
)

type fixedJudge struct {
	v     writejudge.Verdict
	asked []writejudge.Action
}

func (j *fixedJudge) Decide(_ context.Context, a writejudge.Action) writejudge.Verdict {
	j.asked = append(j.asked, a)
	return j.v
}

func highTaintReviewer() (*TaintReviewer, *[]string) {
	return newReviewer(map[string][]persistence.TaintedStepRow{"t": {highRow("t")}},
		map[string]*persistence.Task{"t": rootTask()}, nil, taintlineage.ModeJudge)
}

// GitHub #1288: the change-request gate in mode judge.
func TestReviewForgeWrite1288(t *testing.T) {
	// No repositories: the lineage is unknown, and no judge is asked.
	judge := &fixedJudge{v: writejudge.Verdict{Answer: writejudge.Allow}}
	modeJudge := func(string) taintlineage.Mode { return taintlineage.ModeJudge }
	sig, err := NewTaintReviewer(nil, nil, nil, nil, modeJudge, nil).WithJudge(judge).ReviewForgeWrite(context.Background(), ForgeWrite{ProjectID: "p", TaskID: "t"})
	if err != nil || sig == nil || !sig.LineageUnavailable || len(judge.asked) != 0 {
		t.Fatalf("no lineage: %+v, %v, asked %d", sig, err, len(judge.asked))
	}

	for _, c := range []struct {
		answer  writejudge.Answer
		parks   bool
		denies  bool
		outcome string
	}{
		{writejudge.Allow, false, false, "judge_allowed"},
		{writejudge.Deny, false, true, "judge_denied"},
		{writejudge.Unsure, true, false, "parked"},
	} {
		judge := &fixedJudge{v: writejudge.Verdict{Answer: c.answer, Sentence: "SENTENCE", Reason: "REASON"}}
		tr, outcomes := highTaintReviewer()
		tr.WithJudge(judge)
		sig, err := tr.ReviewForgeWrite(context.Background(), ForgeWrite{ProjectID: "p", TaskID: "t", ExecutionID: "e",
			Describe: func() (string, bool) { return "THE DIFF", false }})
		var denied *WriteDeniedError
		if errors.As(err, &denied) != c.denies || (sig != nil) != c.parks {
			t.Fatalf("%s: %+v, %v", c.answer, sig, err)
		}
		if c.denies && (!strings.Contains(err.Error(), "SENTENCE") || strings.Contains(err.Error(), "REASON")) {
			t.Errorf("the step's error: %v", err)
		}
		if raw, _ := json.Marshal(sig); c.parks && (!sig.JudgeUnsure || strings.Contains(string(raw), "REASON")) {
			t.Errorf("an agent can read the judge's words: %s", raw)
		}
		if len(*outcomes) != 1 || (*outcomes)[0] != c.outcome {
			t.Errorf("%s: outcomes %v", c.answer, *outcomes)
		}
		if a := judge.asked[0]; a.Text != "THE DIFF" || !a.TooLong || a.Surface != "forge" || a.ExecutionID != "e" {
			t.Errorf("asked about %+v", a)
		}
	}
	// No judge: as enforce.
	tr, _ := highTaintReviewer()
	if sig, err := tr.ReviewForgeWrite(context.Background(), ForgeWrite{ProjectID: "p", TaskID: "t"}); err != nil || sig == nil {
		t.Fatalf("no judge: %+v, %v", sig, err)
	}
}
