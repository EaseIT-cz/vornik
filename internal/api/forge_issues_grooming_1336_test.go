package api

// GitHub #1336, found at production (task_20261224224808_dba0fc2ff09452ed):
// the first complete grooming run with writes on. Its comments said that
// nothing had shipped, its log comment proposed issues somebody already had,
// and it showed its first line twice.

import (
	"encoding/json"
	"strings"
	"testing"
)

func comment1336(t *testing.T, s *Server, body string) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"operation": "add_comment", "repo": "o/r", "number": 1, "body": body})
	return decodeQueryResp(t, issueCall(s, string(raw))).Refusal
}

func setCandidates1336(s *Server, snapshot string) {
	s.executionRepo.(*issueExecRepo).exec.StateSnapshot = []byte(snapshot)
}

const candidates1336 = `{"stepResults":{"check":{"working_set_candidates":[20]}}}`

func TestGroomGate1336_AClaimThatNothingShippedIsNotPosted(t *testing.T) {
	s, p, audit := groomServer(t)
	setCandidates1336(s, candidates1336)
	if why := comment1336(t, s, "No work has shipped on this parked enhancement. It waits on a customer."); why != "" {
		t.Fatal(why)
	}
	if len(p.comments) != 1 || strings.Contains(p.comments[0], "shipped") || !strings.Contains(p.comments[0], "It waits on a customer.") {
		t.Fatalf("posted %q", p.comments)
	}
	last := audit.entries[len(audit.entries)-1]
	if !strings.Contains(last.ToolInput, `"claims_removed":1`) {
		t.Errorf("the audit row says what the daemon took out: %s", last.ToolInput)
	}
	why := comment1336(t, s, "Vornik weekly grooming, 2026-12-24:\n\nNothing has shipped.")
	if !strings.Contains(why, "claims that nothing shipped") || len(p.comments) != 1 {
		t.Fatalf("a comment with nothing left is refused, with the reason: %q, %d posted", why, len(p.comments))
	}
}

func TestGroomGate1336_TheAgentIsToldWhatWasTakenOut(t *testing.T) {
	s, _, _ := groomServer(t)
	setCandidates1336(s, candidates1336)
	w := issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"Nothing shipped. It waits."}`)
	if !strings.Contains(w.Body.String(), "claims_removed") {
		t.Fatal(w.Body.String())
	}
}

func TestGroomGate1336_TheHeadingStandsOnce(t *testing.T) {
	s, p, _ := groomServer(t)
	if why := comment1336(t, s, "Vornik weekly grooming, 2026-12-24:\n\nListed 289 issues."); why != "" {
		t.Fatal(why)
	}
	if n := strings.Count(p.comments[0], "Vornik weekly grooming"); n != 1 {
		t.Fatalf("the heading stands %d times: %q", n, p.comments[0])
	}
}

func TestGroomGate1336_AWorkingSetNamesOnlyCandidates(t *testing.T) {
	const wrong, right = "Proposed working set: #1275, #20.", "Proposed working set: #20."
	for name, tc := range map[string]struct{ snapshot, body, want string }{
		"an assigned issue":              {candidates1336, wrong, "#1275, which the daemon's check did not list"},
		"a candidate":                    {candidates1336, right, ""},
		"another issue outside the set":  {candidates1336, "Closed: #1275.", ""},
		"an empty list":                  {`{"stepResults":{"check":{"working_set_candidates":[]}}}`, right, "#20"},
		"a workflow without a check":     {`{"stepResults":{}}`, wrong, ""},
		"no snapshot":                    {``, wrong, ""},
		"a snapshot that does not parse": {`{`, wrong, "fail closed"},
	} {
		t.Run(name, func(t *testing.T) {
			s, p, _ := groomServer(t)
			setCandidates1336(s, tc.snapshot)
			why := comment1336(t, s, tc.body)
			if tc.want == "" && (why != "" || len(p.comments) != 1) {
				t.Fatalf("refused: %q", why)
			}
			if tc.want != "" && (!strings.Contains(why, tc.want) || len(p.comments) != 0) {
				t.Fatalf("refusal %q, want %q, %d posted", why, tc.want, len(p.comments))
			}
		})
	}
}

// Another workflow may use forge_add_comment and say that a fix is not in: that
// is its own, true sentence.
func TestGroomGate1336_AnotherWorkflowsCommentIsPostedWhole(t *testing.T) {
	s, p, audit := groomServer(t)
	setCandidates1336(s, `{"stepResults":{"investigate":{"message":"x"}}}`)
	const body = "The fix has not landed on main. It waits on a review."
	if why := comment1336(t, s, body); why != "" || len(p.comments) != 1 || !strings.Contains(p.comments[0], body) {
		t.Fatalf("refusal %q, posted %q", why, p.comments)
	}
	if last := audit.entries[len(audit.entries)-1]; strings.Contains(last.ToolInput, "claims_removed") {
		t.Errorf("audit: %s", last.ToolInput)
	}
}
