package forge

// GitHub #966: the check run's summary carried the AI-disclosure footer twice.
// postCheckRun received the review body, already footed, and footed it again.
// Found at: production (grinco/headmatch PR 85, the #850 end-to-end test).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/registry"
)

func TestCheckRun966_TheSummaryCarriesTheFooterOnce(t *testing.T) {
	prov := &checkingProvider{fakeProvider: &fakeProvider{}}
	h := newTestPostReviewHandler(fakeResolver{p: prov}, realDiscloser()).WithSecretsDetector(detector801(t))
	fetched, _ := json.Marshal(map[string]any{"diff": "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n x\n+y\n",
		"head_sha": "abc123"})
	verdict, _ := json.Marshal(map[string]any{"review": map[string]any{"approved": false, "summary": "One problem.",
		"findings": []map[string]any{{"file": "a.go", "line": 2, "severity": "minor", "title": "nil", "detail": "y nil"}}}})
	in := executor.SystemStepInput{Task: taskWithJob(forgeapi.ForgeJob{Repo: "o/r", Number: 4}), PrevResult: verdict,
		Step:        &registry.WorkflowStep{GroundFindings: true, CheckRun: true},
		StepResults: map[string]json.RawMessage{"fetch_diff": fetched}}
	if _, err := h.Execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	notice := noticeText()
	if n := strings.Count(prov.gotReview.Body, notice); n != 1 {
		t.Errorf("the review body carries the footer %d times, want 1", n)
	}
	if len(prov.runs) != 1 {
		t.Fatalf("check runs %d, want 1", len(prov.runs))
	}
	if n := strings.Count(prov.runs[0].Summary, notice); n != 1 {
		t.Errorf("the check run summary carries the footer %d times, want 1:\n%s", n, prov.runs[0].Summary)
	}
}
