package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1000 (public agent benchmark design §7.5): the three verbs the
// reproduce script's --compare-models mode runs.

func swarmFixture1000(t *testing.T) (dir, f string, orig []byte) {
	t.Helper()
	orig, err := os.ReadFile("../../configs/swarms/dev-swarm.md")
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	f = filepath.Join(dir, "dev-swarm.md")
	if err := os.WriteFile(f, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, f, orig
}

func TestPinSwarmFilePinsKeepsAndRestores1000(t *testing.T) {
	dir, f, orig := swarmFixture1000(t)
	keep := filepath.Join(dir, "swarm.orig.md")
	sha, err := pinSwarmFile(f, keep, "m-a", 0)
	if err != nil || len(sha) != 64 {
		t.Fatalf("pin: %q %v", sha, err)
	}
	if k, _ := os.ReadFile(keep); string(k) != string(orig) {
		t.Fatal("the original was not kept")
	}
	pinned, _ := os.ReadFile(f)
	if !strings.Contains(string(pinned), "model: m-a") {
		t.Fatal("the file was not pinned")
	}
	// Resume: pinning again to the same model is accepted, same hash.
	if sha2, err := pinSwarmFile(f, keep, "m-a", 0); err != nil || sha2 != sha {
		t.Fatalf("re-pin: %q %v", sha2, err)
	}
	// Arm B pins from the kept original, not from arm A's pin.
	if _, err := pinSwarmFile(f, keep, "m-b", 0); err == nil || !strings.Contains(err.Error(), "pinned to m-a") {
		t.Fatalf("a file pinned to m-a is neither the original nor the m-b pin: must refuse naming m-a, got %v", err)
	}
	if err := restoreSwarmFile(f, keep); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != string(orig) {
		t.Fatal("restore did not write the original back")
	}
	if _, err := os.Stat(keep); !os.IsNotExist(err) {
		t.Fatal("restore left the kept copy")
	}
	if _, err := pinSwarmFile(f, keep, "m-b", 0); err != nil {
		t.Fatalf("pin B after restore: %v", err)
	}
}

func TestPinSwarmFileRefusesForeignFile1000(t *testing.T) {
	dir, f, orig := swarmFixture1000(t)
	keep := filepath.Join(dir, "swarm.orig.md")
	if err := os.WriteFile(keep, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, append([]byte(nil), append(orig, []byte("\nedited by hand\n")...)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pinSwarmFile(f, keep, "m-a", 0); err == nil || !strings.Contains(err.Error(), keep) {
		t.Fatalf("a hand-edited swarm file must be refused naming both paths, got %v", err)
	}
}

func TestRestoreSwarmFileWithoutKeepRefuses1000(t *testing.T) {
	dir, f, _ := swarmFixture1000(t)
	if err := restoreSwarmFile(f, filepath.Join(dir, "absent.md")); err == nil {
		t.Fatal("restore without a kept original must refuse")
	}
}

func stubEndpoint1000(t *testing.T, listed []string, answers string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			var data []map[string]string
			for _, m := range listed {
				data = append(data, map[string]string{"id": m})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case "/v1/chat/completions":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m := answers
			if m == "" {
				m = req.Model
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"model": m,
				"choices": []any{map[string]any{"message": map[string]string{"content": "OK"}}}})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestProbeModel1000(t *testing.T) {
	srv := stubEndpoint1000(t, []string{"m-a", "m-b"}, "")
	defer srv.Close()
	ctx := context.Background()
	if err := probeModel(ctx, srv.Client(), srv.URL+"/v1", "", "m-a"); err != nil {
		t.Fatalf("a listed, served model: %v", err)
	}
	if err := probeModel(ctx, srv.Client(), srv.URL+"/v1", "", "m-c"); err == nil || !strings.Contains(err.Error(), "does not list") {
		t.Fatalf("an unlisted model must be refused, got %v", err)
	}
	other := stubEndpoint1000(t, []string{"m-a", "m-b"}, "m-a")
	defer other.Close()
	if err := probeModel(ctx, other.Client(), other.URL+"/v1", "", "m-b"); err == nil || !strings.Contains(err.Error(), "answered as") {
		t.Fatalf("a model listed but answered by another must be refused, got %v", err)
	}
}

func TestCheckObservedModels1000(t *testing.T) {
	if err := agentbench.CheckObservedModels(map[string]string{"lead": "m-a", "coder": "m-a"}, "m-a"); err != nil {
		t.Fatal(err)
	}
	if err := agentbench.CheckObservedModels(map[string]string{"lead": "m-a", "coder": "m-b"}, "m-a"); err == nil ||
		!strings.Contains(err.Error(), "served m-b where the pin was m-a") {
		t.Fatalf("got %v", err)
	}
	if err := agentbench.CheckObservedModels(map[string]string{"lead": "m-a+m-b"}, "m-a"); err == nil {
		t.Fatal("a role that served two models must be refused")
	}
	if err := agentbench.CheckObservedModels(nil, "m-a"); err != nil {
		t.Fatalf("no roles observed yet is not a mismatch: %v", err)
	}
}

func journalFile1000(t *testing.T, dir, name, runID, pin string, models map[string]string) {
	t.Helper()
	j := agentbench.Journal{Manifest: agentbench.RunManifest{RunID: runID, PinnedModel: pin,
		Arm: agentbench.ArmFields{Name: "arm", Models: models}}}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := j.Write(f); err != nil {
		t.Fatal(err)
	}
}

func TestStampPin1000(t *testing.T) {
	var j agentbench.Journal
	j.Manifest.Arm.Models = map[string]string{"lead": "m-a"}
	if err := stampPin(&j, "m-a", "abc"); err != nil || j.Manifest.PinnedModel != "m-a" || j.Manifest.PinnedSwarmSHA256 != "abc" {
		t.Fatalf("%v %+v", err, j.Manifest)
	}
	j.Manifest.Arm.Models["coder"] = "m-b"
	if err := stampPin(&j, "m-a", "abc"); err == nil {
		t.Fatal("a mismatch must be returned after stamping")
	}
	var unpinned agentbench.Journal
	if err := stampPin(&unpinned, "", ""); err != nil || unpinned.Manifest.PinnedModel != "" {
		t.Fatal("no --expect-model stamps nothing")
	}
}

func TestLoadArmDirectory1000(t *testing.T) {
	dir := t.TempDir()
	journalFile1000(t, dir, "arm-c0-taskbatch-0.json", "r0", "m-a", map[string]string{"lead": "m-a"})
	journalFile1000(t, dir, "arm-c0-taskbatch-1.json", "r1", "m-a", map[string]string{"coder": "m-a"})
	journalFile1000(t, dir, "arm-c0-taskbatch-2.wrong-model.json", "r2", "m-a", map[string]string{"coder": "m-b"})
	if err := os.WriteFile(filepath.Join(dir, "c0-taskbatch-0-tasks.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := loadComparedArm(dir)
	if err != nil {
		t.Fatalf("a directory of batch journals: %v", err)
	}
	if j.Manifest.PinnedModel != "m-a" {
		t.Fatalf("merged pin %q", j.Manifest.PinnedModel)
	}
	// A wrong-model journal under an ordinary name is refused from its pin.
	journalFile1000(t, dir, "arm-c0-taskbatch-3.json", "r3", "m-a", map[string]string{"coder": "m-b"})
	if _, err := loadComparedArm(dir); err == nil || !strings.Contains(err.Error(), "where the pin was") {
		t.Fatalf("got %v", err)
	}
	empty := t.TempDir()
	if _, err := loadComparedArm(empty); err == nil {
		t.Fatal("a directory with no journals must be refused")
	}
}

func TestComparisonPreRegistration1000(t *testing.T) {
	p, err := comparisonPreRegistration("cmp-m-a", "cmp-m-b", 0.10, 0, 0, "abc123", 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("the written pre-registration must validate: %v", err)
	}
	if len(p.IndependentAxes) != 1 || p.IndependentAxes[0] != "models" {
		t.Fatalf("axes %v", p.IndependentAxes)
	}
	if p.SigmaD != inheritedSigmaD || p.SigmaN != inheritedSigmaN || p.ComputedPairs <= 0 {
		t.Fatalf("sizing %+v", p)
	}
	for _, want := range []string{"abc123", "3 repeat", "inherited", "calibrated elsewhere"} {
		if !strings.Contains(p.Rationale, want) {
			t.Errorf("rationale lacks %q: %s", want, p.Rationale)
		}
	}
	own, err := comparisonPreRegistration("a", "b", 0.2, 0.3, 40, "d", 10)
	if err != nil || own.SigmaD != 0.3 || strings.Contains(own.Rationale, "inherited") {
		t.Fatalf("given sigma: %+v %v", own, err)
	}
	if _, err := comparisonPreRegistration("a", "a", 0.1, 0, 0, "d", 3); err == nil {
		t.Fatal("two equal arms must be refused")
	}
}

func TestAcceptancePassRateMetric1000(t *testing.T) {
	run := func(o agentbench.AcceptanceOutcome) agentbench.TaskRun {
		return agentbench.TaskRun{Acceptance: &agentbench.AcceptanceResult{Outcome: o}}
	}
	a := agentbench.Journal{TaskRuns: []agentbench.TaskRun{run(agentbench.AcceptancePassed), run(agentbench.AcceptanceFailed),
		run(agentbench.AcceptanceError), run(agentbench.AcceptanceNotGraded)}}
	b := agentbench.Journal{TaskRuns: []agentbench.TaskRun{run(agentbench.AcceptancePassed), run(agentbench.AcceptancePassed)}}
	d, label, err := compareMetricDelta(acceptancePassRateMetric, a, b, agentbench.Rollup{}, agentbench.Rollup{})
	if err != nil || d != 0.5 || label != "acceptance pass rate" {
		t.Fatalf("got %v %q %v (a: 1 of 2 graded passed; b: 2 of 2)", d, label, err)
	}
	if _, _, err := compareMetricDelta(acceptancePassRateMetric, agentbench.Journal{}, b, agentbench.Rollup{}, agentbench.Rollup{}); err == nil {
		t.Fatal("an ungraded arm must be refused")
	}
}

func TestRollupTakesADirectory1000(t *testing.T) {
	dir := t.TempDir()
	journalFile1000(t, dir, "arm-c0-taskbatch-0.json", "r0", "", nil)
	journalFile1000(t, dir, "arm-c0-taskbatch-1.json", "r1", "", nil)
	if err := os.WriteFile(filepath.Join(dir, "c0-taskbatch-0-tasks.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMergedJournal(benchAgentRollupCmd, []string{dir}); err != nil {
		t.Fatalf("rollup of an arm directory: %v", err)
	}
}

// A pinned file with no kept original (the run's output directory was
// deleted after a crash) must not become the "original": that would lose
// the real one for good.
func TestPinSwarmFileRefusesPinnedFileWithoutKeep1000(t *testing.T) {
	dir, f, _ := swarmFixture1000(t)
	keep := filepath.Join(dir, "swarm.orig.md")
	if _, err := pinSwarmFile(f, keep, "m-a", 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keep); err != nil {
		t.Fatal(err)
	}
	if _, err := pinSwarmFile(f, keep, "m-b", 0); err == nil || !strings.Contains(err.Error(), "already pinned") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(keep); !os.IsNotExist(err) {
		t.Fatal("the pinned file was kept as the original")
	}
}

// Review 31e9 F3: --restore refuses a kept copy of another swarm.
func TestRestoreSwarmFileRefusesAnotherSwarm1000(t *testing.T) {
	dir, f, orig := swarmFixture1000(t)
	keep := filepath.Join(dir, "swarm.orig.md")
	other := strings.Replace(string(orig), "swarmId: dev-swarm", "swarmId: other-swarm", 1)
	if err := os.WriteFile(keep, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreSwarmFile(f, keep); err == nil || !strings.Contains(err.Error(), "other-swarm") {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(f); string(b) != string(orig) {
		t.Fatal("the live file was overwritten")
	}
}

// Review 31e9 F4: a copied batch journal (the same task repeat twice) and a
// journal of another arm are refused by the merge, not counted.
func TestLoadArmDirectoryRefusesDuplicatesAndOtherArms1000(t *testing.T) {
	write := func(dir, name, arm string) {
		j := agentbench.Journal{Manifest: agentbench.RunManifest{RunID: name, Arm: agentbench.ArmFields{Name: arm}},
			TaskRuns: []agentbench.TaskRun{{TaskID: "t1", Repeat: 1}}}
		j.Manifest.ArmKey = j.Manifest.Arm.Key()
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := j.Write(f); err != nil {
			t.Fatal(err)
		}
	}
	dup := t.TempDir()
	write(dup, "arm-c0-taskbatch-0.json", "arm")
	write(dup, "arm-c0-taskbatch-0-copy.json", "arm")
	if _, err := loadComparedArm(dup); err == nil {
		t.Fatal("the same task repeat in two journals must be refused")
	}
	mixed := t.TempDir()
	write(mixed, "a.json", "arm-a")
	write(mixed, "b.json", "arm-b")
	if _, err := loadComparedArm(mixed); err == nil {
		t.Fatal("journals of two arms in one directory must be refused")
	}
}

// GitHub #996 at the merge with #1000: an upstream set-aside batch in an arm
// directory is evidence, not a result, so compare and rollup skip it.
func TestLoadArmDirectorySkipsUpstreamSetAsides996(t *testing.T) {
	dir := t.TempDir()
	journalFile1000(t, dir, "arm-c0-taskbatch-0.json", "r0", "", nil)
	journalFile1000(t, dir, "arm-c0-taskbatch-0-1701-1-2.upstream.json", "r0-old", "", nil)
	j, err := loadComparedArm(dir)
	if err != nil {
		t.Fatalf("an upstream set-aside beside its re-run batch: %v", err)
	}
	if j.Manifest.RunID != "r0" {
		t.Fatalf("loaded %q: the set-aside was read as a result", j.Manifest.RunID)
	}
}
