package registry

import (
	"os"
	"strings"
	"testing"
)

// GitHub #801: the App review workflow parses, validates, and carries the
// step settings the handlers read.
func TestWorkflowAppReview801_Loads(t *testing.T) {
	b, err := os.ReadFile("../../configs/workflows/github-app-review.md")
	if err != nil {
		t.Fatal(err)
	}
	wf, err := ParseWorkflowMarkdown(b, "workflows/github-app-review.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := wf.Validate("workflows/github-app-review.md"); err != nil {
		t.Fatal(err)
	}
	if !wf.Steps["fetch_diff"].MaskSecrets || !wf.Steps["post"].GroundFindings || !wf.Steps["post"].CheckRun || wf.Steps["post"].GatingReviews {
		t.Fatalf("step settings lost: %+v %+v", wf.Steps["fetch_diff"], wf.Steps["post"])
	}
	// CI outcomes design §19.4 (GitHub #872): the triager also reads the CI
	// section, where a scanner's SARIF results are listed.
	if g := wf.Steps["context_t"].Gather; len(g) != 3 || g[0] != "hunt_a" || g[1] != "hunt_b" || g[2] != "fetch_ci" {
		t.Fatalf("gather = %v", g)
	}
	if p := wf.Steps["triage"].Prompt; !strings.Contains(p, "SARIF") || !strings.Contains(p, "untrusted") {
		t.Fatalf("the triage prompt does not take scanner findings in:\n%s", p)
	}
	if wf.Steps["hunt_b"].Prompt == "" || wf.Steps["hunt_b"].Prompt != wf.Steps["hunt_a"].Prompt {
		t.Fatal("the shared hunter prompt did not resolve")
	}
}

// GitHub #1078: the triager's and adjudicator's prompts name the finding
// fields, detail among them, and keep counts out of the summary. Found at:
// production (PR #1056's title-only findings).
func TestWorkflowGithubAppReview1078_PromptsNameDetail(t *testing.T) {
	b, err := os.ReadFile("../../configs/workflows/github-app-review.md")
	if err != nil {
		t.Fatal(err)
	}
	wf, err := ParseWorkflowMarkdown(b, "workflows/github-app-review.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"triage", "adjudicate"} {
		p := strings.Join(strings.Fields(wf.Steps[s].Prompt), " ")
		if !strings.Contains(p, `"detail":"..."`) || !strings.Contains(p, "detail: the concrete failure, in at least one sentence") {
			t.Fatalf("the %s prompt does not name and define the detail field:\n%s", s, p)
		}
	}
	if p := strings.Join(strings.Fields(wf.Steps["triage"].Prompt), " "); !strings.Contains(p, "Keep each finding's detail") {
		t.Fatalf("the triager is not told to keep the detail:\n%s", p)
	}
	if p := strings.Join(strings.Fields(wf.Steps["adjudicate"].Prompt), " "); !strings.Contains(p, "Each kept finding carries detail") {
		t.Fatalf("the adjudicator is not told each kept finding carries detail:\n%s", p)
	}
	if p := strings.Join(strings.Fields(wf.Steps["adjudicate"].Prompt), " "); !strings.Contains(p, "do not count or list the findings") {
		t.Fatalf("the adjudicator's summary is not kept free of counts:\n%s", p)
	}
}
