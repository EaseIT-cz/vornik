package agentbench

// #931: the harness sized and gated every run at alpha 0.05, while the v9
// study tests at alpha 0.025 (Bonferroni over two hypotheses): it needs 40
// pairs and resolves 9.8 points, where the harness reported 33 and 8.9.
// Design: 2026-08-13-agent-quality-benchmark-design.md §12.42.

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMDE931_AlphaSizesAndResolvesTheV9Figures(t *testing.T) {
	for _, c := range []struct {
		alpha      float64
		pairs      int
		resolvable float64
	}{{0, 33, 0.089}, {0.05, 33, 0.089}, {0.025, 40, 0.098}} {
		got, err := RequiredPairsAt(0.204, 0.10, c.alpha)
		if err != nil || got != c.pairs {
			t.Errorf("RequiredPairsAt(alpha %g) = %d, %v; want %d", c.alpha, got, err, c.pairs)
		}
		r, err := ResolvableDeltaAt(0.204, 41, c.alpha)
		if err != nil || math.Abs(r-c.resolvable) > 0.0005 {
			t.Errorf("ResolvableDeltaAt(alpha %g) = %.4f, %v; want %.3f", c.alpha, r, err, c.resolvable)
		}
	}
	for _, bad := range []float64{-0.1, 0.5, 0.6, math.NaN()} {
		if _, err := RequiredPairsAt(0.204, 0.10, bad); err == nil {
			t.Errorf("RequiredPairsAt accepted alpha %g", bad)
		}
	}
}

// Every committed comparison pre-registration keeps its computedPairs at the
// alpha it states (absent = 0.05). The files committed before #931 (dated
// before 2026-11-28) state none, so their bytes and their journals' hash do
// not move; v10 (2026-12-02) is the first to state one.
func TestMDE931_CommittedPreRegistrationsKeepTheirPairs(t *testing.T) {
	files, err := filepath.Glob("preregistrations/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no pre-registrations found: %v", err)
	}
	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(f) < "2026-11-28" && strings.Contains(string(raw), `"alpha"`) {
			t.Errorf("%s states alpha: a committed file's bytes (and its journals' hash) must not move", f)
		}
		var p PreRegistration
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if p.EffectiveKind() != RunKindComparison || p.SigmaD <= 0 {
			continue
		}
		got, err := RequiredPairsAt(p.SigmaD, p.TargetDelta, p.Alpha)
		if err != nil || got != p.ComputedPairs {
			t.Errorf("%s: RequiredPairsAt = %d, %v; the file records %d", filepath.Base(f), got, err, p.ComputedPairs)
		}
		checked++
	}
	t.Logf("%d of %d pre-registrations checked (comparisons with a measured sigma)", checked, len(files))
	if checked == 0 {
		t.Fatal("no comparison pre-registration was checked")
	}
}

func TestMDE931_PreRegistrationRefusesAnAlphaOutOfRange(t *testing.T) {
	base := PreRegistration{Arms: []string{"a", "b"}, Metric: "m", TargetDelta: 0.1, SigmaD: 0.2,
		SigmaN: 41, ComputedPairs: 33, Rationale: "r"}
	for _, a := range []float64{-0.1, 0.5, 0.6} {
		p := base
		p.Alpha = a
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "alpha") {
			t.Errorf("Validate with alpha %g = %v, want an alpha refusal", a, err)
		}
	}
}

// A run at alpha 0.025 with 35 pairs clears the 0.05 requirement (33) but not
// its own (40): Refuse reads the recorded alpha.
func TestMDE931_RefuseGatesAtTheRecordedAlpha(t *testing.T) {
	p, err := CheckPowerAt(0.204, 41, 0.10, 35, 0.025)
	if err != nil {
		t.Fatal(err)
	}
	if p.Alpha != 0.025 || p.RequiredPairs != 40 || p.Adequate {
		t.Fatalf("CheckPowerAt = %+v; want alpha 0.025, 40 required, not adequate", p)
	}
	if err := p.Refuse(); err == nil || !strings.Contains(err.Error(), "needs 40") {
		t.Errorf("Refuse = %v; want a refusal naming 40 pairs", err)
	}
	q, _ := CheckPower(0.204, 41, 0.10, 35)
	if q.Alpha != 0 || q.Refuse() != nil {
		t.Errorf("the default check moved: %+v, %v", q, q.Refuse())
	}
	if b, _ := json.Marshal(q); strings.Contains(string(b), "alpha") {
		t.Errorf("a default PowerCheck serialises alpha, so default journals change bytes: %s", b)
	}
}
