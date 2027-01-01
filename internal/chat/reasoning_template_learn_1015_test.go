package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// GitHub #1015 (reasoning control design, amendment 2026-12-04): a Qwen-style
// chat template on a llama.cpp server whose default is enable_thinking=false
// refuses a reasoning level other than off with HTTP 500. The client learns
// the template variable from that refusal and retries with it.
//
// Found at: e2e-lane (the qwen4 calibration on the bench daemon: every
// knowledge-graph call failed, 30 in two hours, and #1014's circuit followed).
// Regression test at: unit, against a server that answers exactly as the node
// did (measured 2026-12-04). Lower because: the refusal and the retry happen
// inside this client; the server's answers are reproduced byte for byte.

const qwenConflict1015 = `{"error":{"code":500,"message":"\n------------\nWhile executing CallExpression at line 111, column 28 in source:\n...!= 'off' -%}\n        {{- raise_exception('Conflicting thinking settings: enable_...\n                                           ^\nError: Jinja Exception: Conflicting thinking settings: enable_thinking=false with reasoning_effort=low.","type":"server_error"}}`

// qwenNode1015 answers as the measured node: a level other than none without
// enable_thinking=true is the conflict; anything else completes.
type qwenNode1015 struct {
	mu     sync.Mutex
	bodies []map[string]any
	srv    *httptest.Server
}

func newQwenNode1015(t *testing.T, stream bool) *qwenNode1015 {
	t.Helper()
	n := &qwenNode1015{}
	n.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		n.mu.Lock()
		n.bodies = append(n.bodies, body)
		n.mu.Unlock()
		effort, _ := body["reasoning_effort"].(string)
		kw, _ := body["chat_template_kwargs"].(map[string]any)
		thinking, _ := kw["enable_thinking"].(bool)
		if effort != "" && effort != "none" && !thinking {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(qwenConflict1015))
			return
		}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(n.srv.Close)
	return n
}

func (n *qwenNode1015) requests() []map[string]any {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]map[string]any(nil), n.bodies...)
}

func kwVar1015(body map[string]any) any {
	kw, _ := body["chat_template_kwargs"].(map[string]any)
	if kw == nil {
		return nil
	}
	return kw["enable_thinking"]
}

func TestTemplateConflict1015_LearnedFromTheRefusal(t *testing.T) {
	n := newQwenNode1015(t, false)
	c := NewClient(n.srv.URL, "k", "qwen4-35b")
	low := WithReasoningEffort(context.Background(), ReasoningEffortLow)
	if _, err := c.Complete(low, []Message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatalf("the refused call was not recovered: %v", err)
	}
	reqs := n.requests()
	if len(reqs) != 2 || kwVar1015(reqs[0]) != nil || kwVar1015(reqs[1]) != true || reqs[1]["reasoning_effort"] != "low" {
		t.Fatalf("want the refused request then one retry with enable_thinking=true beside reasoning_effort=low; got %v", reqs)
	}
	// Learned: the next call sends it on its first request.
	if _, err := c.Complete(low, []Message{{Role: "user", Content: "again"}}); err != nil {
		t.Fatal(err)
	}
	if reqs := n.requests(); len(reqs) != 3 || kwVar1015(reqs[2]) != true {
		t.Fatalf("the learned variable was not sent first: %v", reqs)
	}
	// Off sends it false; no level sends nothing.
	if _, err := c.Complete(WithReasoningEffort(context.Background(), ReasoningEffortOff), []Message{{Role: "user", Content: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Complete(context.Background(), []Message{{Role: "user", Content: "y"}}); err != nil {
		t.Fatal(err)
	}
	reqs = n.requests()
	if kwVar1015(reqs[3]) != false || kwVar1015(reqs[4]) != nil {
		t.Fatalf("off: %v, no level: %v", reqs[3]["chat_template_kwargs"], reqs[4]["chat_template_kwargs"])
	}
}

// A configured variable is the operator's; it is never replaced, and a call
// that still conflicts with it is an ordinary error (review 03f0 F1).
func TestTemplateConflict1015_ConfiguredVariableIsNotSecondGuessed(t *testing.T) {
	n := newQwenNode1015(t, false)
	c := NewClient(n.srv.URL, "k", "qwen4-35b", WithReasoningTemplateVariables(map[string]string{"qwen4-35b": "reasoning"}))
	_, err := c.Complete(WithReasoningEffort(context.Background(), ReasoningEffortLow), []Message{{Role: "user", Content: "hi"}})
	if err == nil {
		t.Fatal("a conflict with a configured variable was retried away")
	}
	if len(n.requests()) != 1 {
		t.Fatalf("a configured variable's conflict was retried: %d requests", len(n.requests()))
	}
}

func TestTemplateConflict1015_AnOrdinary500IsNotRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":500,"message":"out of memory"}}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k", "qwen4-35b")
	if _, err := c.Complete(WithReasoningEffort(context.Background(), ReasoningEffortLow), []Message{{Role: "user", Content: "hi"}}); err == nil || calls != 1 {
		t.Fatalf("err %v after %d calls; want the error after one call", err, calls)
	}
}

func TestTemplateConflict1015_TheStreamPathLearnsToo(t *testing.T) {
	n := newQwenNode1015(t, true)
	c := NewClient(n.srv.URL, "k", "qwen4-35b")
	if _, err := c.CompleteWithToolsStream(WithReasoningEffort(context.Background(), ReasoningEffortLow),
		[]Message{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
		t.Fatalf("the refused stream was not recovered: %v", err)
	}
	if reqs := n.requests(); len(reqs) != 2 || kwVar1015(reqs[1]) != true {
		t.Fatalf("want one retry with enable_thinking=true; got %v", reqs)
	}
}

func TestTemplateVariableConflict1015_Recognizer(t *testing.T) {
	gw := func(status int, msg string) error { return &GatewayError{Status: status, Message: msg} }
	cases := []struct {
		name string
		err  error
		want string
		ok   bool
	}{
		{"the measured message", gw(500, "Error: Jinja Exception: Conflicting thinking settings: enable_thinking=false with reasoning_effort=low."), "enable_thinking", true},
		{"sides swapped (review e798 F1)", gw(500, "conflicting thinking settings: reasoning_effort=low with enable_thinking=false"), "enable_thinking", true},
		{"Cohere's variable", gw(400, "Conflicting thinking settings: reasoning=false with reasoning_effort=medium"), "reasoning", true},
		{"only the field named", gw(500, "Conflicting thinking settings: reasoning_effort=low"), "", false},
		{"two template variables (review 03f0 F2)", gw(500, "Conflicting thinking settings: enable_thinking=false with thinking=true"), "", false},
		{"another 500", gw(500, "out of memory"), "", false},
		{"a 404 with the wording", gw(404, "Conflicting thinking settings: enable_thinking=false with reasoning_effort=low"), "", false},
		{"not a gateway error", errors.New("Conflicting thinking settings: enable_thinking=false with reasoning_effort=low"), "", false},
	}
	for _, c := range cases {
		got, ok := templateVariableConflict(c.err)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: (%q, %v), want (%q, %v)", c.name, got, ok, c.want, c.ok)
		}
	}
	// The body is read when the message is empty.
	if v, ok := templateVariableConflict(&GatewayError{Status: 500, Body: qwenConflict1015}); !ok || v != "enable_thinking" {
		t.Errorf("from the body: (%q, %v)", v, ok)
	}
}

// Review e798 F3: the learned retry is counted as "learned".
func TestTemplateConflict1015_CountedAsLearned(t *testing.T) {
	n := newQwenNode1015(t, false)
	m := NewMetrics(prometheus.NewRegistry())
	c := NewClient(n.srv.URL, "k", "qwen4-35b")
	c.SetMetrics(m)
	if _, err := c.Complete(WithReasoningEffort(context.Background(), ReasoningEffortLow), []Message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ToFloat64(m.ReasoningRequests.WithLabelValues("qwen4-35b", ReasoningEffortLow, string(ReasoningLearned))); got != 1 {
		t.Fatalf("applied=learned count %v, want 1", got)
	}
}

// Review e798 F2: a 400 that names reasoning_effort as its param AND carries
// the conflict wording is a conflict: the field is kept and the variable
// learned, not remembered as a field refusal.
func TestTemplateConflict1015_ConflictWinsOverTheFieldRefusal(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		if kwVar1015(body) != true {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"param":"reasoning_effort","message":"Conflicting thinking settings: enable_thinking=false with reasoning_effort=low"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k", "qwen4-35b")
	if _, err := c.Complete(WithReasoningEffort(context.Background(), ReasoningEffortLow), []Message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || bodies[1]["reasoning_effort"] != "low" || kwVar1015(bodies[1]) != true {
		t.Fatalf("want a retry that keeps reasoning_effort and adds enable_thinking; got %v", bodies)
	}
	if later := reasoningLevelToSend(srv.URL, "qwen4-35b", ReasoningEffortLow); later != ReasoningEffortLow {
		t.Fatalf("the conflict was remembered as a refused level: later calls get %q", later)
	}
}
