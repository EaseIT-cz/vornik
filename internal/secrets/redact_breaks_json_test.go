package secrets

import (
	"encoding/json"
	"strings"
	"testing"
)

// Measured 2026-08-20 on the bench: 120 of 180 "missing required keys" rungs had
// a redaction of result.json recorded. The agent had written a valid file, and the
// daemon's redaction left a text that was no JSON, so every required key was
// reported as missing. Until #1498 a finding that took the quotes with it did that.
func TestRedact_QuotedSpanKeepsJSONStructure(t *testing.T) {
	payload := `{"analysis":{"complexity":"standard","test_case_ids":["a8Kd93jXqLm2","Zk19QpRt7vB4","Nx72HsWy5cQ8"],"test_cases_pinned":3}}`
	var quoted []Finding
	for _, id := range []string{`"a8Kd93jXqLm2"`, `"Zk19QpRt7vB4"`} {
		i := strings.Index(payload, id)
		if i < 0 {
			t.Fatalf("fixture does not contain %s", id)
		}
		quoted = append(quoted, Finding{Type: "entropy", Start: i, End: i + len(id)})
	}
	out := Redact([]byte(payload), quoted)
	want := `{"analysis":{"complexity":"standard","test_case_ids":["[REDACTED:entropy]","[REDACTED:entropy]","Nx72HsWy5cQ8"],"test_cases_pinned":3}}`
	if string(out) != want || !json.Valid(out) {
		t.Errorf("got  %s\nwant %s", out, want)
	}
}
