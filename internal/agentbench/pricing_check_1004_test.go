package agentbench

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// GitHub #1004 finding 10 (agent-quality benchmark design §12.49): the
// journal says which observed models were priced at the table's fallback.
func TestUnpricedModels1004(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "pricing.yaml")
	if err := os.WriteFile(p, []byte("models:\n  known-model: { input: 1, output: 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := UnpricedModels(p, map[string]string{"coder": "known-model", "lead": "route/odd-model", "tester": "route/odd-model"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"route/odd-model"}) {
		t.Fatalf("unpriced %v", got)
	}
	if got, _ := UnpricedModels(p, map[string]string{"coder": "known-model"}); len(got) != 0 {
		t.Fatalf("a priced model was reported: %v", got)
	}
	if _, err := UnpricedModels(filepath.Join(dir, "missing.yaml"), nil); err == nil {
		t.Fatal("an unreadable table must be an error, not 'all priced'")
	}
}

func TestMergeUnionsUnpricedModels1004(t *testing.T) {
	arm := ArmFields{HarnessVersion: HarnessVersion, Name: "a", TaskSetSHA256: "set"}
	mk := func(checked bool, unpriced ...string) Journal {
		return Journal{Manifest: RunManifest{RunID: "r", Arm: arm, ArmKey: arm.Key(), PricingChecked: checked, UnpricedModels: unpriced}}
	}
	m, err := MergeJournals(mk(true, "b"), mk(true, "a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Manifest.PricingChecked || !reflect.DeepEqual(m.Manifest.UnpricedModels, []string{"a", "b"}) {
		t.Fatalf("merged %v %v", m.Manifest.PricingChecked, m.Manifest.UnpricedModels)
	}
	if m, _ := MergeJournals(mk(true), mk(false)); m.Manifest.PricingChecked {
		t.Fatal("a merge with an unchecked batch reads as checked")
	}
}
