package taintlineage

import "testing"

// GitHub #1288: mode judge holds what enforce holds, and without a model it is
// enforce.
func TestJudge1288_DecidesAsEnforce(t *testing.T) {
	high := StepTaint{Used: true, MaxSeverity: SeverityHigh, RequiresReview: true, Sources: []Source{{Tool: "web_fetch", Severity: SeverityHigh}}, FullHash: "h"}
	unknown := StepTaint{Used: true, MaxSeverity: SeverityUnknown, Sources: []Source{{Tool: "x", Severity: SeverityUnknown}}, FullHash: "u"}
	for name, roll := range map[string]TaskTaint{
		"clean": Rollup(nil, nil, true), "high": Rollup([]StepTaint{high}, nil, true),
		"unknown": Rollup([]StepTaint{unknown}, nil, true), "walk": Rollup(nil, nil, false),
	} {
		for _, latch := range [][]string{nil, {roll.SourceSetHash}} {
			judge, enforce := Decide(ModeJudge, roll, latch), Decide(ModeEnforce, roll, latch)
			if judge.Park != enforce.Park || judge.RequiresReview != enforce.RequiresReview {
				t.Errorf("%s: judge %+v, enforce %+v", name, judge, enforce)
			}
		}
	}
	for mode, holds := range map[Mode]bool{ModeOff: false, ModeAdvisory: false, ModeEnforce: true, ModeJudge: true} {
		if mode.Holds() != holds {
			t.Errorf("%s holds: %v", mode, !holds)
		}
	}
}

func TestJudge1288_Effective(t *testing.T) {
	for _, c := range []struct {
		project, daemon Setting
		mode            Mode
		model           string
	}{
		{Setting{}, Setting{}, ModeAdvisory, ""},
		{Setting{Mode: "judge"}, Setting{}, ModeEnforce, ""},
		{Setting{Mode: "judge", JudgeModel: " "}, Setting{}, ModeEnforce, ""},
		{Setting{Mode: "judge"}, Setting{JudgeModel: "d"}, ModeJudge, "d"},
		{Setting{Mode: "judge", JudgeModel: "p"}, Setting{JudgeModel: "d"}, ModeJudge, "p"},
		{Setting{JudgeModel: "p"}, Setting{Mode: "judge", JudgeModel: "d"}, ModeJudge, "p"},
		{Setting{Mode: "off"}, Setting{Mode: "judge", JudgeModel: "d"}, ModeOff, "d"},
	} {
		if mode, model := Effective(c.project, c.daemon); mode != c.mode || model != c.model {
			t.Errorf("%+v over %+v: %s %q", c.project, c.daemon, mode, model)
		}
	}
}
