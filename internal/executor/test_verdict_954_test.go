package executor

// GitHub #954: a step's own report about the project's tests rides its
// outcome row, read the way the gates read testing.passed (envelope-aware), so
// instincts can tell a run whose tests failed from one whose tests passed.
// Design: https://docs.vornik.io

import "testing"

func TestTestVerdictFromResult954(t *testing.T) {
	for _, c := range []struct {
		name, result, want string
	}{
		{"passed at top level", `{"testing":{"passed":true,"cases":[]}}`, "passed"},
		{"failed at top level", `{"testing":{"passed":false}}`, "failed"},
		{"inside the envelope's message", `{"status":"ok","message":"{\"testing\":{\"passed\":false}}"}`, "failed"},
		{"no testing block", `{"implementation":{"committed":true}}`, ""},
		{"not a boolean", `{"testing":{"passed":"yes"}}`, ""},
		{"not JSON", `garbage`, ""},
		{"empty", ``, ""},
	} {
		if got := testVerdictFromResult([]byte(c.result)); got != c.want {
			t.Errorf("%s: testVerdictFromResult = %q, want %q", c.name, got, c.want)
		}
	}
}
