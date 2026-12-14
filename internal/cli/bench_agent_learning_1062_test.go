package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1062 D (agent-quality benchmark design, amendment 2026-12-09
// #1062 D): the run stamp, the pilot check's exit codes, and compare's
// refusal of a learning claim.

func TestStampLearningActs_1062(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := &agentbench.SQLTraceStore{DB: db, Dialect: agentbench.SQLite}
	newJournal := func() agentbench.Journal {
		return agentbench.Journal{TaskRuns: []agentbench.TaskRun{
			{TaskID: "a", Repeat: 1, ExecutionIDs: []string{"e1"}},
			{TaskID: "a", Repeat: 2, ExecutionIDs: []string{"e2"}},
		}}
	}
	var warn bytes.Buffer
	j := newJournal()
	stampLearningActs(context.Background(), store, &j, &warn)
	if j.Manifest.LearningActsExamined || j.TaskRuns[0].LearningActsExamined || j.TaskRuns[0].LearningActs != nil {
		t.Fatalf("a store without the tables must read as not examined: %+v", j.TaskRuns[0])
	}
	for _, q := range []string{
		`CREATE TABLE instinct_applications (id TEXT, instinct_id TEXT, task_id TEXT, surface TEXT, result TEXT, applied_at TEXT, execution_id TEXT, step_id TEXT)`,
		`CREATE TABLE executions (id TEXT, project_id TEXT, workflow_id TEXT, created_at TEXT, started_at TEXT)`,
		`CREATE TABLE workflow_healing_candidates (id TEXT, project_id TEXT, workflow_id TEXT, status TEXT, promoted_at TEXT)`,
		`CREATE TABLE workflow_healing_trials (id TEXT, candidate_id TEXT, evidence_execution_ids TEXT)`,
		`INSERT INTO instinct_applications VALUES ('a1','i','t','step_retry','ignored','x','e1','s'), ('a2','i','t','new_surface','ignored','x','e1','s')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	warn.Reset()
	j = newJournal()
	stampLearningActs(context.Background(), store, &j, &warn)
	if !j.Manifest.LearningActsExamined || !j.TaskRuns[0].LearningActsExamined || !j.TaskRuns[1].LearningActsExamined {
		t.Fatal("both runs were read: each must say so")
	}
	if j.TaskRuns[0].LearningActs["instinct:step_retry"] != 1 || agentbench.RunActed(j.TaskRuns[1].LearningActs) {
		t.Fatalf("acts keyed by execution: repeat 1 %v, repeat 2 %v", j.TaskRuns[0].LearningActs, j.TaskRuns[1].LearningActs)
	}
	if !strings.Contains(warn.String(), "new_surface") {
		t.Fatalf("an unlisted surface must be named: %q", warn.String())
	}
}

func writeJSON1062(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func gatedPreReg1062() agentbench.PreRegistration {
	return agentbench.PreRegistration{Arms: []string{"A", "B"}, Metric: "finish_rate", TargetDelta: 0.05, SigmaD: 0.3, SigmaN: 30,
		ComputedPairs: 274, Rationale: "r", LearningGate: &agentbench.LearningGate{Arms: []string{"B"}, PilotRuns: 3,
			MinActedShare: 0.5, AssumedEffect: 0.1, PilotEvidence: "pilot"}}
}

func runsJournal1062(phase string, pattern string) agentbench.Journal {
	j := agentbench.Journal{}
	j.Manifest.Phase = phase
	j.Manifest.Arm.Name = "B"
	j.Manifest.PreRegistration = gatedPreReg1062()
	for _, c := range pattern {
		r := agentbench.TaskRun{TaskID: "t"}
		switch c {
		case 'a':
			r.LearningActsExamined, r.LearningActs = true, map[string]int{"instinct:step_retry": 1}
		case '.':
			r.LearningActsExamined = true
		}
		j.TaskRuns = append(j.TaskRuns, r)
	}
	return j
}

func TestPilotCheckExitCodes_1062(t *testing.T) {
	dir := t.TempDir()
	pre := filepath.Join(dir, "prereg.json")
	writeJSON1062(t, pre, gatedPreReg1062())
	run := func(arm string, journals map[string]agentbench.Journal) (int, string) {
		jd := t.TempDir()
		for name, j := range journals {
			writeJSON1062(t, filepath.Join(jd, name), j)
		}
		benchPilotPreReg, benchPilotArm = pre, arm
		var out bytes.Buffer
		benchAgentPilotCmd.SetOut(&out)
		err := runBenchAgentPilotCheck(benchAgentPilotCmd, []string{jd})
		return ExitCodeOf(err), out.String()
	}
	cases := []struct {
		name     string
		arm      string
		journals map[string]agentbench.Journal
		code     int
	}{
		{"not yet", "B", map[string]agentbench.Journal{"1.json": runsJournal1062("", "a")}, agentbench.PilotNotYet},
		{"passed, warm-up ignored", "B", map[string]agentbench.Journal{"0.json": runsJournal1062(agentbench.PhaseWarmup, "..."), "1.json": runsJournal1062("", "aa.")}, agentbench.PilotPassed},
		{"below the floor", "B", map[string]agentbench.Journal{"1.json": runsJournal1062("", "a.."), "2.json": runsJournal1062("", "aaaa")}, agentbench.PilotBelowFloor},
		{"skipped, then filled", "B", map[string]agentbench.Journal{"1.json": runsJournal1062("", "a?a.")}, agentbench.PilotPassed},
		{"not examined", "B", map[string]agentbench.Journal{"1.json": runsJournal1062("", "????a")}, agentbench.PilotNotExamined},
		{"ungated arm", "A", map[string]agentbench.Journal{"1.json": runsJournal1062("", "aaa")}, agentbench.PilotUsage},
	}
	for _, c := range cases {
		if code, out := run(c.arm, c.journals); code != c.code {
			t.Errorf("%s: exit %d, want %d (%s)", c.name, code, c.code, out)
		}
	}
	jd := t.TempDir()
	_ = os.WriteFile(filepath.Join(jd, "broken.json"), []byte("{"), 0o600)
	benchPilotPreReg, benchPilotArm = pre, "B"
	if code := ExitCodeOf(runBenchAgentPilotCheck(benchAgentPilotCmd, []string{jd})); code != agentbench.PilotReadError {
		t.Errorf("an unreadable journal: exit %d, want %d", code, agentbench.PilotReadError)
	}
}

func TestLearningClaimRefusal_1062(t *testing.T) {
	if r := learningClaimRefusal(runsJournal1062("", "aa..")); r != "" {
		t.Errorf("at the floor: refused %q", r)
	}
	if r := learningClaimRefusal(runsJournal1062("", "a...")); !strings.Contains(r, "learning did not act") {
		t.Errorf("below the floor: %q", r)
	}
	if r := learningClaimRefusal(runsJournal1062("", "aaa?")); !strings.Contains(r, "not examined for 1 runs") {
		t.Errorf("an unexamined run: %q", r)
	}
	ungated := runsJournal1062("", "....")
	ungated.Manifest.Arm.Name = "A"
	if r := learningClaimRefusal(ungated); r != "" {
		t.Errorf("an ungated arm: refused %q", r)
	}
	none := runsJournal1062("", "....")
	none.Manifest.PreRegistration.LearningGate = nil
	if r := learningClaimRefusal(none); r != "" {
		t.Errorf("no learning gate: refused %q", r)
	}
}

func TestStampLearningRefusesInPlace_1062(t *testing.T) {
	benchStampOutDir = ""
	if err := runBenchAgentStampLearning(benchAgentStampLearningCmd, []string{"x.json"}); err == nil || !strings.Contains(err.Error(), "--out") {
		t.Fatalf("no --out: %v", err)
	}
}
