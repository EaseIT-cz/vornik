package agentbench

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

// GitHub #1062 D (agent-quality benchmark design, amendment 2026-12-09
// #1062 D): a learning study records what learning did on each run, and a
// pilot gate stops an arm whose learning does not act.

func seedLearningActs1062(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`CREATE TABLE instinct_applications (id TEXT, instinct_id TEXT, task_id TEXT, surface TEXT, result TEXT, applied_at TEXT, execution_id TEXT, step_id TEXT)`,
		`CREATE TABLE executions (id TEXT, project_id TEXT, workflow_id TEXT, created_at TEXT, started_at TEXT)`,
		`CREATE TABLE workflow_healing_candidates (id TEXT, project_id TEXT, workflow_id TEXT, status TEXT, promoted_at TEXT)`,
		`CREATE TABLE workflow_healing_trials (id TEXT, candidate_id TEXT, evidence_execution_ids TEXT)`,
		// Repeat 1 (e1): a lead-recovery overlay, a budget tier, a shown and a
		// withheld retry lesson, and an operator-only UI row.
		`INSERT INTO instinct_applications VALUES ('a1','i','t','lead_recovery','succeeded','2026-12-09','e1','s')`,
		`INSERT INTO instinct_applications VALUES ('a2','i','t','tool_budget','ignored','2026-12-09','e1','s')`,
		`INSERT INTO instinct_applications VALUES ('a3','i','t','step_retry','ignored','2026-12-09','e1','s_shape_retry')`,
		`INSERT INTO instinct_applications VALUES ('a4','i','t','step_retry','withheld_failed','2026-12-09','e1','s_shape_retry')`,
		`INSERT INTO instinct_applications VALUES ('a5','i','t','failed_task_ui','ignored','2026-12-09','e1','s')`,
		`INSERT INTO instinct_applications VALUES ('a6','i','t','future_surface','ignored','2026-12-09','e1','s')`,
		// Repeat 2 (e2) of the same task: nothing of its own.
		`INSERT INTO executions VALUES ('e1','p','wf','2026-12-09T10:00:00Z','2026-12-09T10:00:00Z')`,
		`INSERT INTO executions VALUES ('e2','p','wf','2026-12-09T09:00:00Z','2026-12-09T09:00:00Z')`,
		`INSERT INTO executions VALUES ('e3','p','other','2026-12-09T11:00:00Z','2026-12-09T11:00:00Z')`,
		// wf was promoted at 09:30: after e2 started, before e1.
		`INSERT INTO workflow_healing_candidates VALUES ('c1','p','wf','promoted','2026-12-09T09:30:00Z')`,
		`INSERT INTO workflow_healing_candidates VALUES ('c2','p','other','proposed',NULL)`,
		`INSERT INTO workflow_healing_trials VALUES ('tr1','c2','["e3","e9"]')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func TestLearningActsPerExecution_1062(t *testing.T) {
	db := newLedgerDB(t)
	seedLearningActs1062(t, db)
	store := &SQLTraceStore{DB: db, Dialect: SQLite}
	acts, unknown, err := store.LearningActs(context.Background(), []string{"e1"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"instinct:lead_recovery": 1, "instinct:tool_budget": 1, "instinct:step_retry": 1, "healing:promoted_workflow": 1}
	if len(acts) != len(want) {
		t.Fatalf("acts %v, want %v (withheld, operator-only and unknown surfaces are not acts)", acts, want)
	}
	for k, v := range want {
		if acts[k] != v {
			t.Errorf("%s = %d, want %d", k, acts[k], v)
		}
	}
	if strings.Join(unknown, ",") != "future_surface" {
		t.Errorf("unknown surfaces %v, want future_surface named", unknown)
	}
	acts, _, err = store.LearningActs(context.Background(), []string{"e2"})
	if err != nil || len(acts) != 0 {
		t.Fatalf("the sibling repeat: acts %v err %v; want none (promotion came after it started)", acts, err)
	}
	acts, _, err = store.LearningActs(context.Background(), []string{"e3"})
	if err != nil || acts["healing:trial"] != 1 || len(acts) != 1 {
		t.Fatalf("a trial on e3: acts %v err %v", acts, err)
	}
	if !RunActed(map[string]int{"healing:trial": 1}) || RunActed(map[string]int{}) || RunActed(nil) {
		t.Fatal("RunActed: any count above zero acts")
	}
}

func TestLearningActsWithoutTheTablesIsAnError_1062(t *testing.T) {
	store := &SQLTraceStore{DB: newLedgerDB(t), Dialect: SQLite}
	if _, _, err := store.LearningActs(context.Background(), []string{"e1"}); err == nil {
		t.Fatal("a store that cannot be read must read as not examined, never as no acts")
	}
}

func validGatePreReg1062() PreRegistration {
	return PreRegistration{Arms: []string{"A", "B", "D"}, Metric: "finish_rate", TargetDelta: 0.05, SigmaD: 0.3, SigmaN: 30,
		ComputedPairs: 274, Rationale: "r", LearningGate: &LearningGate{Arms: []string{"B", "D"}, PilotRuns: 15,
			MinActedShare: 0.2, AssumedEffect: 0.25, PilotEvidence: "sha256:abc"}}
}

func TestLearningGateValidate_1062(t *testing.T) {
	if err := validGatePreReg1062().validateLearningGate(); err != nil {
		t.Fatalf("a valid gate refused: %v", err)
	}
	cases := map[string]func(g *LearningGate, p *PreRegistration){
		"no arms":                func(g *LearningGate, _ *PreRegistration) { g.Arms = nil },
		"arm not pre-registered": func(g *LearningGate, _ *PreRegistration) { g.Arms = []string{"B", "Z"} },
		"pilot of zero":          func(g *LearningGate, _ *PreRegistration) { g.PilotRuns = 0 },
		"pilot beyond the pairs": func(g *LearningGate, _ *PreRegistration) { g.PilotRuns = 275 },
		"share of zero":          func(g *LearningGate, _ *PreRegistration) { g.MinActedShare = 0 },
		"share above one":        func(g *LearningGate, _ *PreRegistration) { g.MinActedShare = 1.1 },
		"effect of zero":         func(g *LearningGate, _ *PreRegistration) { g.AssumedEffect = 0 },
		"rate effect above one":  func(g *LearningGate, _ *PreRegistration) { g.AssumedEffect = 1.5 },
		"floor below delta/e":    func(g *LearningGate, _ *PreRegistration) { g.MinActedShare = 0.19 },
		"delta above effect":     func(g *LearningGate, p *PreRegistration) { p.TargetDelta = 0.3; g.MinActedShare = 1 },
		"no pilot evidence":      func(g *LearningGate, _ *PreRegistration) { g.PilotEvidence = " " },
	}
	for name, mutate := range cases {
		p := validGatePreReg1062()
		g := *p.LearningGate
		mutate(&g, &p)
		p.LearningGate = &g
		if err := p.validateLearningGate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The floor exactly at targetDelta / assumedEffect is accepted.
	p := validGatePreReg1062()
	p.TargetDelta, p.LearningGate.AssumedEffect, p.LearningGate.MinActedShare = 0.07, 0.35, 0.2
	if err := p.validateLearningGate(); err != nil {
		t.Errorf("the floor at the boundary: %v", err)
	}
	// A token metric may assume an effect above 1.
	p = validGatePreReg1062()
	p.Metric, p.TargetDelta, p.LearningGate.AssumedEffect = "tokens_per_task", 500, 2500
	if err := p.validateLearningGate(); err != nil {
		t.Errorf("a token metric: %v", err)
	}
	// A measurement kind refuses the block.
	p = validGatePreReg1062()
	p.Kind = RunKindCalibration
	if err := p.validateLearningGate(); err == nil {
		t.Error("a calibration kind accepted a learning gate")
	}
}

// A pre-registration without the block serializes as before, so its hash
// does not move.
func TestLearningGateOmitted_1062(t *testing.T) {
	p := validGatePreReg1062()
	p.LearningGate = nil
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "learningGate") {
		t.Fatalf("an absent gate must not appear: %s", b)
	}
}

func pilotRuns1062(pattern string) []PilotRun {
	var runs []PilotRun
	for _, c := range pattern {
		switch c {
		case 'a':
			runs = append(runs, PilotRun{Examined: true, Acts: map[string]int{"instinct:step_retry": 1}})
		case '.':
			runs = append(runs, PilotRun{Examined: true, Acts: map[string]int{}})
		case '?':
			runs = append(runs, PilotRun{})
		}
	}
	return runs
}

func TestPilotVerdict_1062(t *testing.T) {
	g := LearningGate{PilotRuns: 5, MinActedShare: 0.4}
	cases := []struct {
		runs string
		code int
	}{
		{"aa", PilotNotYet},                  // too few
		{"aa...", PilotPassed},               // 2 of 5 = 0.4
		{"a....", PilotBelowFloor},           // 1 of 5
		{"a?a...", PilotPassed},              // the unexamined run is skipped; the pilot is a,a,.,.,.
		{"??????a", PilotNotExamined},        // more skips than pilotRuns before the pilot filled
		{"aa...........", PilotPassed},       // later idle runs never change a passed pilot
		{"a....aaaaaaaaaa", PilotBelowFloor}, // nor rescue a failed one
	}
	for _, c := range cases {
		got := PilotVerdict(g, pilotRuns1062(c.runs))
		if got.Code != c.code {
			t.Errorf("%q: code %d, want %d (%s)", c.runs, got.Code, c.code, got.Summary)
		}
	}
	below := PilotVerdict(g, pilotRuns1062("a...."))
	if !strings.Contains(below.Summary, "instinct:step_retry=1") || !strings.Contains(below.Summary, "0.20") {
		t.Errorf("a failing pilot names the share and each kind: %q", below.Summary)
	}
}
