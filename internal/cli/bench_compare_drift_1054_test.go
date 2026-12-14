package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// GitHub #1054 (found 2026-12-07 in production: a community comparison on CE
// 2026.12.2): every --compare-models arm was refused by preflight 3c on the
// swarm file pin-swarm itself wrote, because pin-swarm removes each role's
// modelTier (and, with --min-role-max-tokens, raises maxTokens) and the
// drift guard exempted neither. Regression test at the level found: the
// shipped dev-swarm template, pinned by the real pinSwarmFile, through the
// real guard script that preflight 3c sources.

// pinModel1054 is the model every arm in these tests is pinned to.
const pinModel1054 = "zai.glm-5"

type driftTrees1054 struct{ repo, cfg, tasks, swarmFile string }

func newDriftTrees1054(t *testing.T) driftTrees1054 {
	t.Helper()
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cfg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg, "swarms"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfg, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile1054(t, filepath.Join(repo, "configs/swarms/dev-swarm.md"), filepath.Join(cfg, "swarms/dev-swarm.md"))
	copyFile1054(t, filepath.Join(repo, "configs/workflows/dev-pipeline.md"), filepath.Join(cfg, "workflows/dev-pipeline.md"))
	tasks := filepath.Join(cfg, "tasks.json")
	if err := os.WriteFile(tasks, []byte(`[{"id":"t1","workflow":"dev-pipeline"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	return driftTrees1054{repo: repo, cfg: cfg, tasks: tasks, swarmFile: filepath.Join(cfg, "swarms/dev-swarm.md")}
}

func copyFile1054(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// guard runs bench_assert_config_matches_build as preflight 3c calls it.
func (d driftTrees1054) guard(t *testing.T, pinnedSHA string, floor int) (string, error) {
	t.Helper()
	n := ""
	if floor > 0 {
		n = strconv.Itoa(floor)
	}
	cmd := exec.Command("bash", "-c", `. "$1"; bench_assert_config_matches_build "$2" "$3" dev-swarm "$4" "$5" "" "$6" "$7"`,
		"guard", filepath.Join(d.repo, "scripts/bench-config-drift-guard.sh"), d.cfg, filepath.Join(d.repo, "configs"), d.tasks, pinModel1054, pinnedSHA, n)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestCompareModelsPinPassesTheDriftGuard_1054(t *testing.T) {
	for _, floor := range []int{0, 16384} {
		d := newDriftTrees1054(t)
		sha, err := pinSwarmFile(d.swarmFile, filepath.Join(d.cfg, "swarm.orig.md"), pinModel1054, floor)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := d.guard(t, sha, floor); err != nil {
			t.Fatalf("floor %d: the guard refused pin-swarm's own file: %v\n%s", floor, err, out)
		}
	}
}

func TestCompareModelsPinDriftGuardStillRefuses_1054(t *testing.T) {
	d := newDriftTrees1054(t)
	sha, err := pinSwarmFile(d.swarmFile, filepath.Join(d.cfg, "swarm.orig.md"), pinModel1054, 16384)
	if err != nil {
		t.Fatal(err)
	}
	// Without the pin's hash, the pin's changes are drift, as before.
	if out, err := d.guard(t, "", 0); err == nil || !strings.Contains(out, "modelTier") {
		t.Fatalf("no pinned hash: want a modelTier refusal, got %v\n%s", err, out)
	}
	// A floor other than the one the pin used: the raised caps do not match.
	if out, err := d.guard(t, sha, 8192); err == nil || !strings.Contains(out, "maxTokens") {
		t.Fatalf("wrong floor: want a maxTokens refusal, got %v\n%s", err, out)
	}
	// A modelTier added to the pinned file, with that file's hash passed:
	// pin-swarm never writes one (review 83d7 F1).
	pinned, _ := os.ReadFile(d.swarmFile)
	tiered := strings.Replace(string(pinned), "maxTokens: 16384", "modelTier: \"coding\"\n    maxTokens: 16384", 1)
	if tiered == string(pinned) {
		t.Fatal("setup: no 16384 cap to anchor the modelTier on")
	}
	if err := os.WriteFile(d.swarmFile, []byte(tiered), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := sha256.Sum256([]byte(tiered))
	if out, err := d.guard(t, hex.EncodeToString(ts[:]), 16384); err == nil || !strings.Contains(out, "modelTier") {
		t.Fatalf("hand-added modelTier at its own hash: want a modelTier refusal, got %v\n%s", err, out)
	}
	if err := os.WriteFile(d.swarmFile, pinned, 0o600); err != nil {
		t.Fatal(err)
	}
	// A hand edit after the pin: the file's hash is not the pin's.
	b, _ := os.ReadFile(d.swarmFile)
	edited := strings.Replace(string(b), "maxTokens: 16384", "maxTokens: 32768", 1)
	if err := os.WriteFile(d.swarmFile, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(edited))
	if out, err := d.guard(t, sha, 16384); err == nil || !strings.Contains(out, "pinned") {
		t.Fatalf("hand edit after the pin: want a refusal naming the pin, got %v\n%s", err, out)
	}
	// Even a matching hash does not admit a cap above the floor rule.
	if out, err := d.guard(t, hex.EncodeToString(sum[:]), 16384); err == nil || !strings.Contains(out, "maxTokens") {
		t.Fatalf("hash of a hand-raised cap: want a maxTokens refusal, got %v\n%s", err, out)
	}
}
