package architecture

// GitHub #1073 (autonomy black box design, amendment 2026-12-11): a reader
// that applies a counterfactual override must go through
// counterfactual.ForTask, which honours a block only on a replay the engine
// created. ExtractPayload reads any task's block; only readers that merely
// restrict (IsReplay) may call it. A new caller fails here until it is
// listed with the reason it only restricts. Both lists are file-exact and
// fail in the strict direction: a new legitimate file (a helper, a non-test
// engine file) must be added here deliberately.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// extractPayloadRestrictors is a list of {file, why} rather than a map
// literal: the CE export's purity grep refuses any line that opens with a
// quoted path under internal/enterprise, and a map key opens its line
// (main CI run 50112307850, 2026-12-17).
var extractPayloadRestrictors = restrictorSet([]struct{ file, why string }{
	{file: "internal/executor/replay_containment_1076.go", why: "IsReplay: a replay refuses actions outside it (#1076)"},
	{file: "internal/executor/container.go", why: "IsReplay: a replay needs a per-task key"},
	{file: "internal/enterprise/instinct/replay/replay.go", why: "IsReplay: a replay is never chosen as a lesson's source failure (#1069)"},
})

func restrictorSet(list []struct{ file, why string }) map[string]string {
	m := make(map[string]string, len(list))
	for _, r := range list {
		m[r.file] = r.why
	}
	return m
}

func TestCounterfactualOverridesGoThroughForTask_1073(t *testing.T) {
	root := moduleRoot(t)
	examined := 0
	var found, origin []string
	walkRoot := filepath.Join(root, "internal")
	err := filepath.WalkDir(walkRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if repowalk.SkipDir(walkRoot, p, d.Name(), "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if strings.HasPrefix(rel, "internal/counterfactual/") {
			return nil
		}
		examined++
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		// Any qualifier, so an aliased import cannot hide a caller (review 6da1).
		if strings.Contains(string(b), ".ExtractPayload(") && strings.Contains(string(b), "internal/counterfactual\"") {
			found = append(found, rel)
		}
		if strings.Contains(string(b), "TaskGoalOriginCounterfactual") {
			origin = append(origin, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	for _, f := range found {
		if _, ok := extractPayloadRestrictors[f]; !ok {
			t.Errorf("%s calls counterfactual.ExtractPayload: use counterfactual.ForTask for an override, or list it here if it only restricts", f)
		}
	}
	// The trust anchor (review 6da1): only the engine stamps a replay's goal
	// origin; the constant is declared in persistence and used nowhere else.
	for _, f := range origin {
		// The #1077 repotest suite is test support, imported only by tests: it
		// seeds replay tasks to prove the learning filters drop them. Named
		// by file, so the exemption cannot widen to the package (review 8563).
		if f != "internal/persistence/goal_origin.go" && f != "internal/enterprise/blackbox/engine/counterfactual.go" &&
			f != "internal/persistence/repotest/replay_exclusion_1077_suite.go" &&
			f != "internal/persistence/repotest/activity_suite.go" { // #250: the same, for Home's feed
			t.Errorf("%s names TaskGoalOriginCounterfactual: only the Black Box engine may create a task with that goal origin", f)
		}
	}
	t.Logf("examined %d Go files under internal/; %d call ExtractPayload, all listed restrictors; %d name the counterfactual goal origin", examined, len(found), len(origin))
}
