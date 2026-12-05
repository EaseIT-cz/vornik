package chat

import (
	"context"
	"errors"
	"testing"
	"time"
)

// GitHub #1014 (model-health breaker design, amendment 2026-12-05): a model
// server's refusal raised while rendering the chat template is a request
// error, never a health signal. On the qwen4 bench (2026-12-04) the
// knowledge-graph extractor's requests met a Qwen template that refused them
// with HTTP 500; five opened the circuit and the agents' next steps failed
// with MODEL_UNHEALTHY.
//
// Found at: e2e-lane (the qwen4 calibration on the bench daemon).
// Regression test at: unit, through the real gate with the measured body.
// Lower because: the classification is the whole defect, and the gate
// exercises it end to end.

// templateBody1014 is the measured llama.cpp answer (status 500).
const templateBody1014 = `{"error":{"code":500,"message":"\n------------\nWhile executing CallExpression at line 111, column 28 in source:\n...!= 'off' -%}\n        {{- raise_exception('Conflicting thinking settings: enable_...\n                                           ^\nError: Jinja Exception: Conflicting thinking settings: enable_thinking=false with reasoning_effort=low.","type":"server_error"}}`

func templateErr1014(int64) error {
	return &GatewayError{Status: 500, Body: templateBody1014}
}

func TestIsTemplateRejection1014(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"the measured body, typed 500", &GatewayError{Status: 500, Body: templateBody1014}, true},
		{"the message, typed 400", &GatewayError{Status: 400, Message: "Error: Jinja Exception: something undefined"}, true},
		{"a Python server's render error", errors.New("jinja2.exceptions.UndefinedError: 'tools' is undefined"), true},
		{"the Qwen refusal without the engine's prefix", errors.New("Conflicting thinking settings: enable_thinking=false with reasoning_effort=low"), true},
		{"the proxy's code", errors.New("TEMPLATE_REJECTED: the model server's chat template refused the request"), true},
		{"an ordinary 500", &GatewayError{Status: 500, Message: "out of memory"}, false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := IsTemplateRejection(c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTemplateRejection1014_IsNotInfra(t *testing.T) {
	if IsUpstreamInfraError(templateErr1014(1)) {
		t.Fatal("a template rejection (500) classified as an infra failure")
	}
	if !IsUpstreamInfraError(&GatewayError{Status: 500, Message: "out of memory"}) {
		t.Fatal("an ordinary 500 must still be an infra failure")
	}
}

func TestTemplateRejection1014_DoesNotOpenTheCircuit(t *testing.T) {
	clk := &clock{t: time.Now()}
	inner := &fakeInner{model: "m1014a", errFn: templateErr1014}
	g := newGate(inner, testCfg(), clk.now)
	for i := 0; i < 10; i++ {
		if _, err := g.Complete(context.Background(), nil); IsModelUnhealthy(err) {
			t.Fatalf("call %d was fast-rejected: template rejections opened the circuit", i)
		}
	}
	if got := inner.calls.Load(); got != 10 {
		t.Fatalf("every call must reach the server; calls=%d", got)
	}
	// The same count of ordinary 500s opens it.
	g2 := newGate(&fakeInner{model: "m1014a", errFn: alwaysInfra}, testCfg(), clk.now)
	for i := 0; i < 5; i++ {
		_, _ = g2.Complete(context.Background(), nil)
	}
	if _, err := g2.Complete(context.Background(), nil); !IsModelUnhealthy(err) {
		t.Fatalf("five ordinary 500s must open the circuit; got %v", err)
	}
}

// RECORDED AS SUCCESS, not as nothing: a success resets the consecutive run,
// so MinSamples-1 failures, a template rejection and one more failure do not
// trip; a gate that recorded nothing would (the §5.3c pattern, inverted).
func TestTemplateRejection1014_RecordedAsSuccessNotNothing(t *testing.T) {
	clk := &clock{t: time.Now()}
	inner := &fakeInner{model: "m1014b"}
	cfg := testCfg()
	cfg.FailureRate = 1
	g := newGate(inner, cfg, clk.now)
	inner.errFn = alwaysInfra
	for i := 0; i < cfg.MinSamples-1; i++ {
		_, _ = g.Complete(context.Background(), nil)
	}
	inner.errFn = templateErr1014
	_, _ = g.Complete(context.Background(), nil)
	inner.errFn = alwaysInfra
	_, _ = g.Complete(context.Background(), nil)
	if _, err := g.Complete(context.Background(), nil); IsModelUnhealthy(err) {
		t.Fatalf("the template rejection was not recorded as a success (the run was not reset): %v", err)
	}
}

func TestTemplateRejection1014_CountedForTheDoctor(t *testing.T) {
	clk := &clock{t: time.Now()}
	g := newGate(&fakeInner{model: "m1014c", errFn: templateErr1014}, testCfg(), clk.now)
	for i := 0; i < 3; i++ {
		_, _ = g.Complete(context.Background(), nil)
	}
	var found bool
	for _, r := range TemplateRejections() {
		if r.Model == "m1014c" {
			found = true
			if r.Count != 3 || r.Last.IsZero() {
				t.Fatalf("model m1014c: count %d last %v, want 3 and a time", r.Count, r.Last)
			}
		}
	}
	if !found {
		t.Fatal("the rejections were not counted")
	}
}

// The learned-variable record the doctor reads: per model, the earliest
// learned variable, a count of other variables learned on other endpoints,
// and never the endpoint.
func TestLearnedTemplateVariables1014(t *testing.T) {
	rememberLearnedTemplateVar("http://a.internal:8080/v1", "m1014-learn", "enable_thinking")
	time.Sleep(2 * time.Millisecond)
	rememberLearnedTemplateVar("http://b.internal:8080/v1", "m1014-learn", "thinking")
	rememberLearnedTemplateVar("http://a.internal:8080/v1", "m1014-other", "reasoning")
	got := map[string]LearnedTemplateVariable{}
	for _, l := range LearnedTemplateVariables() {
		got[l.Model] = l
	}
	if l := got["m1014-learn"]; l.Variable != "enable_thinking" || l.Others != 1 {
		t.Fatalf("m1014-learn: %+v, want the earliest (enable_thinking) and one other", l)
	}
	if l := got["m1014-other"]; l.Variable != "reasoning" || l.Others != 0 {
		t.Fatalf("m1014-other: %+v", l)
	}
	if v := learnedTemplateVar("http://b.internal:8080/v1", "m1014-learn"); v != "thinking" {
		t.Fatalf("the per-endpoint lookup: %q", v)
	}
}
