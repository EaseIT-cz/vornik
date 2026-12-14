package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1062 E: `bench agent learn` ticks the bench daemon's instinct
// worker every N completed warm-up runs, restart-safe, and stops at the
// freeze.

type learnDaemon1062 struct {
	mu     sync.Mutex
	every  int
	frozen bool
	ticks  int
	fail   bool // the tick route answers 500 once
}

func (d *learnDaemon1062) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch r.URL.Path {
	case "/api/v1/admin/bench/learned-state":
		_ = json.NewEncoder(w).Encode(map[string]any{"instinct_every": d.every, "frozen": d.frozen})
	case "/api/v1/admin/bench/instinct-tick":
		if d.frozen {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"LEARNING_FROZEN","message":"frozen"}}`))
			return
		}
		if d.fail {
			d.fail = false
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"INSTINCT_TICK_FAILED","message":"boom"}}`))
			return
		}
		d.ticks++
		_ = json.NewEncoder(w).Encode(map[string]any{"ran": true, "outcomes_scanned": 100, "distilled": 1, "duration_ms": 900})
	default:
		http.NotFound(w, r)
	}
}

// warmupDir1062 writes n warm-up task runs into a run directory.
func warmupDir1062(t *testing.T, dir string, n int) {
	t.Helper()
	j := agentbench.Journal{}
	j.Manifest.Phase = agentbench.PhaseWarmup
	for i := 0; i < n; i++ {
		j.TaskRuns = append(j.TaskRuns, agentbench.TaskRun{TaskID: "t"})
	}
	writeJSON1062(t, filepath.Join(dir, "warmup-taskbatch-0.json"), j)
}

func runLearn1062(t *testing.T, dir string, every int) (string, error) {
	t.Helper()
	benchLearnRunDir, benchLearnEvery = dir, every
	var out bytes.Buffer
	benchAgentLearnCmd.SetOut(&out)
	err := runBenchAgentLearn(benchAgentLearnCmd, nil)
	return out.String(), err
}

func readLearn1062(t *testing.T, dir string) agentbench.LearnState {
	t.Helper()
	var st agentbench.LearnState
	b, err := os.ReadFile(filepath.Join(dir, "learn.json"))
	if err != nil {
		return st
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestBenchAgentLearn_1062(t *testing.T) {
	d := &learnDaemon1062{every: 5}
	srv := httptest.NewServer(d)
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "sk-admin")
	dir := t.TempDir()

	if _, err := runLearn1062(t, dir, 4); err == nil || !strings.Contains(err.Error(), "instinct_every") {
		t.Fatalf("--learn-every 4 against a daemon at 5: %v, want a mismatch refusal", err)
	}

	warmupDir1062(t, dir, 4)
	if _, err := runLearn1062(t, dir, 5); err != nil || d.ticks != 0 {
		t.Fatalf("4 runs: %v, %d ticks; want none", err, d.ticks)
	}
	warmupDir1062(t, dir, 5)
	if _, err := runLearn1062(t, dir, 5); err != nil || d.ticks != 1 {
		t.Fatalf("5 runs: %v, %d ticks; want 1", err, d.ticks)
	}
	if _, err := runLearn1062(t, dir, 5); err != nil || d.ticks != 1 {
		t.Fatalf("5 runs again: %v, %d ticks; want still 1", err, d.ticks)
	}

	// A crash between the intent and the result: the route fails once; the
	// next call re-ticks at the intent's run count and records it there.
	warmupDir1062(t, dir, 10)
	d.fail = true
	if _, err := runLearn1062(t, dir, 5); err == nil {
		t.Fatal("a failed tick route must fail the command")
	}
	st := readLearn1062(t, dir)
	if last := st.Events[len(st.Events)-1]; last.Step != agentbench.LearnStepIntent || last.Runs != 10 {
		t.Fatalf("after a failed tick, the last event %+v, want the intent at 10", last)
	}
	warmupDir1062(t, dir, 12)
	if _, err := runLearn1062(t, dir, 5); err != nil || d.ticks != 2 {
		t.Fatalf("resume: %v, %d ticks; want 2", err, d.ticks)
	}
	st = readLearn1062(t, dir)
	if last := st.Events[len(st.Events)-1]; last.Step != agentbench.LearnStepTick || last.Runs != 10 || last.Distilled != 1 {
		t.Fatalf("resumed tick %+v, want a tick recorded at 10", last)
	}

	// The freeze: a stop event, and nothing after it.
	d.frozen = true
	warmupDir1062(t, dir, 20)
	out, err := runLearn1062(t, dir, 5)
	if err != nil || !strings.Contains(out, "frozen") {
		t.Fatalf("frozen: %v %q", err, out)
	}
	if st := readLearn1062(t, dir); st.Events[len(st.Events)-1].Step != agentbench.LearnStepStop {
		t.Fatalf("frozen: last event %+v, want a stop", st.Events[len(st.Events)-1])
	}
}

// Review b77b: a measured journal left in the run directory does not count
// as warm-up runs.
func TestCompletedWarmupRunsSkipsMeasured_1062(t *testing.T) {
	dir := t.TempDir()
	warmupDir1062(t, dir, 3)
	m := agentbench.Journal{}
	for i := 0; i < 9; i++ {
		m.TaskRuns = append(m.TaskRuns, agentbench.TaskRun{TaskID: "t"})
	}
	writeJSON1062(t, filepath.Join(dir, "measure-taskbatch-0.json"), m)
	if n, err := completedWarmupRuns(dir); err != nil || n != 3 {
		t.Fatalf("counted %d (%v), want the 3 warm-up runs only", n, err)
	}
}
