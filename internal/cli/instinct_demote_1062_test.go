package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// GitHub #1062 B: `vornikctl instinct demote` posts the shape and dry-run
// flag to the admin endpoint and prints what was (or would be) demoted.
func TestInstinctDemote_PostsAndPrints_1062(t *testing.T) {
	var got map[string]any
	instinctHTTPStub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/instincts/demote" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(instinctDemoteWire{Shape: "retry-resolved", DryRun: true, Instincts: []instinctEntry{
			{ID: "ins_9", Status: "active", ProjectID: "p1", Action: "retrying the step resolved the output_cap failure"},
		}})
	})
	instinctDemoteShape, instinctDemoteDryRun, instinctDemoteJSON = "retry-resolved", true, false
	defer func() { instinctDemoteShape, instinctDemoteDryRun = "", false }()
	out, err := captureStdoutFn(t, func() error { return runInstinctDemote(nil, nil) })
	if err != nil {
		t.Fatal(err)
	}
	if got["shape"] != "retry-resolved" || got["dry_run"] != true {
		t.Fatalf("posted %v", got)
	}
	if !strings.Contains(out, "Would demote 1 retry-resolved") || !strings.Contains(out, "ins_9") {
		t.Fatalf("output %q", out)
	}
	instinctDemoteShape = "everything"
	if err := runInstinctDemote(nil, nil); err == nil {
		t.Fatal("an unknown shape must be refused before any request")
	}
}

// GitHub #1062 B item 2: show prints a swap lesson's gate counts, and says
// the gate does not apply to any other lesson.
func TestInstinctShow_BaseRate_1062(t *testing.T) {
	out, _ := captureStdoutFn(t, func() error {
		printBaseRate(&instinctBaseRateWire{LessonOK: 30, LessonN: 40, BaseOK: 22, BaseN: 40, Gate: "passed"})
		printBaseRate(nil)
		return nil
	})
	if !strings.Contains(out, "passed (lesson 30/40 ok, base 22/40 ok") || !strings.Contains(out, "not applicable") {
		t.Fatalf("output %q", out)
	}
}
