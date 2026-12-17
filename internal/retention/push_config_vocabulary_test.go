package retention

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestPushConfigStatusVocabulary requires every broker_actions status in the
// schema's CHECK, on both drivers, to be in exactly one of
// pushConfigNonFinalActionStatuses (the predicate's list) and
// pushConfigFinalActionStatuses, both in retention.go. A status added to the
// schema and placed in neither would be treated as final, so the sweep could
// delete a bearer token while that action's push is still owed (GitHub #1127,
// review findings 7 and R2-1). The test cannot judge whether a status was
// placed in the right list; that stays the author's decision, made next to the
// predicate.
//
// It reads schema SOURCE text. The live schema of each driver is exercised by
// RunRetentionSweepSuite's push-config case, which seeds every status and so
// fails on a status the CHECK refuses.
func TestPushConfigStatusVocabulary(t *testing.T) {
	seen := map[string]int{}
	for _, st := range pushConfigNonFinalActionStatuses {
		seen[st]++
	}
	for _, st := range pushConfigFinalActionStatuses {
		seen[st]++
	}
	for st, n := range seen {
		if n != 1 {
			t.Errorf("status %q is in %d lists, want exactly 1", st, n)
		}
	}
	var classed []string
	for st := range seen {
		classed = append(classed, st)
	}
	sort.Strings(classed)

	if !strings.Contains(pushConfigSettledWhere, "b.status IN ('"+strings.Join(pushConfigNonFinalActionStatuses, "','")+"')") {
		t.Errorf("pushConfigSettledWhere does not name pushConfigNonFinalActionStatuses:\n%s", pushConfigSettledWhere)
	}

	create := regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS broker_actions \((.*?)\n\)`)
	statusCheck := regexp.MustCompile(`\bstatus\s+TEXT NOT NULL CHECK \(status IN \(([^)]*)\)\)`)
	alter := regexp.MustCompile(`(?is)ALTER TABLE (IF EXISTS )?broker_actions[^;]*\bstatus\b`)
	for _, path := range []string{"../persistence/migrations.go", "../persistence/sqlite/schema.go"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src := string(raw)
		tables := create.FindAllStringSubmatch(src, -1)
		if len(tables) != 1 {
			t.Fatalf("%s: %d CREATE TABLE broker_actions statements, want 1; update this test to read the status CHECK", path, len(tables))
		}
		checks := statusCheck.FindAllStringSubmatch(tables[0][1], -1)
		if len(checks) != 1 {
			t.Fatalf("%s: %d status CHECK clauses in broker_actions, want 1 in the form `status TEXT NOT NULL CHECK (status IN (...))`", path, len(checks))
		}
		if m := alter.FindString(src); m != "" {
			t.Fatalf("%s: an ALTER TABLE broker_actions touches status, which this test does not read:\n%s", path, m)
		}
		var schema []string
		for _, v := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(checks[0][1], -1) {
			schema = append(schema, v[1])
		}
		sort.Strings(schema)
		if strings.Join(schema, ",") != strings.Join(classed, ",") {
			t.Errorf("%s broker_actions statuses %v; push-config lists %v", path, schema, classed)
		}
	}
}
