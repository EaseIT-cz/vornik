package forge

// GitHub #1078: the review of PR #1056 (2026-12-07) posted four findings
// as a title only, two of them major, and its summary named six findings
// while the body listed four. Found at: production. Tests at: integration
// (the real forge.post_review handler, a fake provider), the level
// closest to production a unit of this package reaches.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
)

const diff1078 = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,3 @@\n x\n+y\n+z\n"

func run1078(t *testing.T, findings []map[string]any) (*checkingProvider, string) {
	t.Helper()
	prov := &checkingProvider{fakeProvider: &fakeProvider{}}
	h := newTestPostReviewHandler(fakeResolver{p: prov}, realDiscloser()).WithSecretsDetector(detector801(t))
	fetched, _ := json.Marshal(map[string]any{"diff": diff1078, "head_sha": "abc123"})
	verdict, _ := json.Marshal(map[string]any{"review": map[string]any{"approved": false,
		"summary": "The change adds y and z.", "findings": findings}})
	in := executor.SystemStepInput{Task: taskWithJob(forgeapi.ForgeJob{Repo: "o/r", Number: 1056}), PrevResult: verdict,
		Step:        &registry.WorkflowStep{GroundFindings: true, CheckRun: true},
		StepResults: map[string]json.RawMessage{"fetch_diff": fetched}}
	if _, err := h.Execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	return prov, prov.gotReview.Body
}

func TestPostReview1078_TitleOnlyFindingIsNotPostedBare(t *testing.T) {
	prov, body := run1078(t, []map[string]any{
		{"file": "a.go", "line": 2, "severity": "major", "title": "AI Act disclosure dropped"},
		{"file": "a.go", "line": 3, "severity": "minor", "title": "z unchecked", "description": "z is read before it is set."},
	})
	const none = "No explanation was produced for this finding."
	c := prov.gotReview.Comments
	if len(c) != 2 || !strings.Contains(c[0].Body, none) || !strings.Contains(c[1].Body, "z is read before it is set.") {
		t.Fatalf("inline comments: %+v", c)
	}
	if !strings.Contains(body, "**AI Act disclosure dropped** "+none) || !strings.Contains(body, "z is read before it is set.") ||
		!strings.Contains(body, "1 findings came without an explanation") {
		t.Fatalf("body:\n%s", body)
	}
	a := prov.runs[0].Annotations
	if len(a) != 2 || a[0]["message"] != none || a[1]["message"] != "z is read before it is set." {
		t.Fatalf("annotations: %+v", a)
	}
}

func TestPostReview1078_BodyCountsOnlyPostedFindings(t *testing.T) {
	_, body := run1078(t, []map[string]any{
		{"file": "a.go", "line": 2, "severity": "major", "title": "t", "detail": "d"},
		{"file": "a.go", "line": 1, "severity": "nit", "title": "off the diff", "detail": "d2"},
	})
	if !strings.Contains(body, "Vornik posts 1 findings, listed below.") ||
		!strings.Contains(body, "written before 1 findings were dropped") {
		t.Fatalf("body:\n%s", body)
	}
	_, body = run1078(t, []map[string]any{{"file": "a.go", "line": 2, "severity": "major", "title": "t", "detail": "d"}})
	if !strings.Contains(body, "Vornik posts 1 findings, listed below.") || strings.Contains(body, "were dropped") ||
		strings.Contains(body, "without an explanation") {
		t.Fatalf("body:\n%s", body)
	}
}

// GitHub #1078 review round 1: the explanation is read under each of its
// four names, detail first, and a whitespace-only detail falls through.
func TestReviewFinding1078_DetailAliases(t *testing.T) {
	for in, want := range map[string]string{
		`{"detail":"d","description":"x","explanation":"y","body":"z"}`: "d",
		`{"detail":" ","description":"x","explanation":"y","body":"z"}`: "x",
		`{"explanation":"y","body":"z"}`:                                "y",
		`{"body":"z"}`:                                                  "z",
		`{"title":"t"}`:                                                 "",
	} {
		var f reviewFinding
		if err := json.Unmarshal([]byte(in), &f); err != nil || f.Detail != want {
			t.Errorf("%s: detail %q, err %v; want %q", in, f.Detail, err, want)
		}
	}
}

// GitHub #1078 review round 1: before the aliases, a finding key Vornik does
// not read was ignored whatever its type. A non-string description,
// explanation or body must not fail the whole verdict's decode, which every
// extractReview caller (gating, canary scoring, the grounded post) reads.
func TestReviewFinding1078_NonStringAliasDoesNotFailTheVerdict(t *testing.T) {
	prev := []byte(`{"review":{"approved":false,"summary":"s","findings":[
		{"file":"a.go","line":2,"severity":"major","title":"t","body":{"x":1},"explanation":3,"description":["d"]},
		{"file":"a.go","line":3,"severity":"minor","title":"u","body":"b"}]}}`)
	r := extractReview(prev, "")
	if r == nil || len(r.Findings) != 2 || r.Findings[0].Detail != "" || r.Findings[1].Detail != "b" {
		t.Fatalf("review: %+v", r)
	}
	if ev := gatingEvent(prev, "", ""); ev != forgeapi.ReviewRequestChanges {
		t.Fatalf("gating event %q, want request changes", ev)
	}
}

// recordingDetector is detector801 that keeps every text it scanned.
type recordingDetector struct {
	secrets.Detector
	scanned []string
}

func (r *recordingDetector) Scan(text []byte) []secrets.Finding {
	r.scanned = append(r.scanned, string(text))
	return r.Detector.Scan(text)
}

// GitHub #1078 review round 2: the detector sees every byte of a posted
// finding's detail, the placeholder included, so "the scan covers what is
// posted" is executable, not a comment. A finding the scan drops is not
// counted as posted without an explanation.
func TestGround1078_ScanCoversThePlaceholder(t *testing.T) {
	added, _ := parseAddedLines([]byte(diff1078))
	d := &recordingDetector{Detector: detector801(t)}
	g := groundFindings([]reviewFinding{
		{File: "a.go", Line: 2, Severity: "major", Title: "t"},
		{File: "a.go", Line: 3, Severity: "major", Title: "AKIAIOSFODNN7EXAMPLE"},
	}, added, d)
	if len(g.Kept) != 1 || g.Kept[0].Detail != noDetail || g.NoDetail != 1 || g.Echoed != 1 {
		t.Fatalf("ground = %+v", g)
	}
	if len(d.scanned) != 2 || !strings.HasSuffix(d.scanned[0], "\n"+noDetail) {
		t.Fatalf("the scan did not cover the placeholder: %q", d.scanned)
	}
}
