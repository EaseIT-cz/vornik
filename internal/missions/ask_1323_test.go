package missions

import "testing"

// GitHub #1323 (operator, 2026-12-24): what the operator had to do stood in the
// last sentence, after task ids and history, with no word on how to answer.
func TestAskedText_1323(t *testing.T) {
	for args, want := range map[string]string{
		`{"question":"Install the modules, please.","answers":["Installed","Leave #1303"," "],"details":"Two tasks failed."}`: "Install the modules, please.\n\nYou can answer:\n- Installed\n- Leave #1303\n\nMore: Two tasks failed.",
		`{"question":"Which bed first?"}`: "Which bed first?",
		`{"question":" "}`:                "",
	} {
		if got := askedText(args); got != want {
			t.Errorf("askedText(%s) = %q, want %q", args, got, want)
		}
	}
}
