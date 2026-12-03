package executor

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #995 (step-result payload normalization design §2). Found at
// e2e-lane (the v3 calibration of vllm/qwen3.8:27b: 39 of 262 runs ended at
// the test gate on "invalid character '[' in string escape code"). Lower
// because: the gate's verdict is decided by normalizedResultPayload and the
// gate evaluator on the result bytes; the bench adds a container that writes
// them.

func TestRepairJSONEscapes995(t *testing.T) {
	for _, c := range []struct {
		in, want string
		n        int
	}{
		{`{"m":"a \[b\]"}`, `{"m":"a \\[b\\]"}`, 2},
		{`{"m":"\( \d"}`, `{"m":"\\( \\d"}`, 2},
		{`{"m":"\u12"}`, `{"m":"\\u12"}`, 1},
		{`{"m":"\u12zz"}`, `{"m":"\\u12zz"}`, 1},
		{`{"m":"\" \\ \/ \b \f \n \r \t \u00e9"}`, `{"m":"\" \\ \/ \b \f \n \r \t \u00e9"}`, 0},
		{`{"m":"x"} \[`, `{"m":"x"} \[`, 0}, // outside a string: untouched
		{`{"m":"say \"\[hi\"","k":"\["}`, `{"m":"say \"\\[hi\"","k":"\\["}`, 2},
	} {
		got, n := repairJSONEscapes([]byte(c.in))
		if string(got) != c.want || n != c.n {
			t.Errorf("repair(%s) = %s, %d; want %s, %d", c.in, got, n, c.want, c.n)
		}
		if n > 0 && !json.Valid(got) && json.Valid([]byte(c.want)) {
			t.Errorf("repair(%s) is not valid JSON", c.in)
		}
	}
	valid := []byte(`{"a":"b"}`)
	if got, n := repairJSONEscapes(valid); n != 0 || &got[0] != &valid[0] {
		t.Error("zero repairs must return the input itself")
	}
}

// The recorded shape: an envelope whose message carries the gate payload,
// with a \[ in the text the model wrote.
const recorded995 = `{"status":"COMPLETED","message":"Tests run: see output \[x\] passed. {\"testing\":{\"acceptance_met\":true,\"tests_run\":3}}"}`

func TestNormalizedResultPayload995_AnUndefinedEscapeIsRepaired(t *testing.T) {
	if json.Valid([]byte(recorded995)) {
		t.Fatal("the fixture must be invalid JSON, as the recorded result was")
	}
	got, err := normalizedResultPayload([]byte(recorded995))
	if err != nil {
		t.Fatalf("normalizedResultPayload: %v", err)
	}
	payload, ok := got["testing"].(map[string]any)
	if !ok || payload["acceptance_met"] != true {
		t.Fatalf("testing not hoisted: %+v", got)
	}
	if msg, _ := got["message"].(string); !strings.Contains(msg, `\[x\]`) {
		t.Fatalf("the backslash the model wrote is kept: %q", msg)
	}
}

func TestGate995_TheRecordedShapeRoutesOnItsCondition(t *testing.T) {
	step := registry.WorkflowStep{Gates: []registry.WorkflowGate{
		{Condition: "testing.acceptance_met == true", Target: "done"},
		{Condition: "testing.acceptance_met == false", Target: "fix"},
	}}
	next, trace, err := evaluateGateStepTraced(step, json.RawMessage(recorded995))
	if err != nil || next != "done" {
		t.Fatalf("next = %q, err = %v", next, err)
	}
	// The repair is visible in the trace (review adf1 F1): the result
	// carries two undefined escapes.
	if trace.EscapeRepairs != 2 {
		t.Fatalf("EscapeRepairs = %d, want 2", trace.EscapeRepairs)
	}
}

func TestGate995_AnUnrepairableResultShowsTheBytesAtTheError(t *testing.T) {
	pad := strings.Repeat("x", 400)
	bad := `{"status":"COMPLETED","message":"` + pad + `","broken": tru}`
	step := registry.WorkflowStep{Gates: []registry.WorkflowGate{{Condition: "status == \"COMPLETED\"", Target: "done"}}}
	_, _, err := evaluateGateStepTraced(step, json.RawMessage(bad))
	if err == nil {
		t.Fatal("an unrepairable result passed the gate")
	}
	if !strings.Contains(err.Error(), `"broken": tru}`) {
		t.Fatalf("the error does not show the bytes at the parse error: %v", err)
	}
}
