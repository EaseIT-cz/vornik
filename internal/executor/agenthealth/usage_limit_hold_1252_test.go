package agenthealth

import (
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1252: an agent reports a used-up allowance as the proxy's text. Its
// circuit then holds five minutes, and the retry of a rejected task waits as
// long: held for 30 s instead, it would be rejected again ten times, and a
// typed reject spends no attempt to end that.
func TestUsageLimit1252_TheRetryWaitsForTheAgentCircuit(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 23, 23, 9, 0, 0, time.UTC)}
	r := NewRegistry(Config{Health: agentCfg(), Enabled: true, Now: clk.now})
	for i := 0; i < 3; i++ {
		r.Record("m1", false, errors.New("LLM call failed: UPSTREAM_RATE_LIMITED: the model provider refused the call: its usage limit is reached"))
	}
	_, _, err := r.Gate("m1")
	want := clk.t.Add(5 * time.Minute)
	if at, basis, ok := r.NextAdmission(err); !ok || !at.Equal(want) || basis != AdmissionHalfOpenAt {
		t.Fatalf("got %v %q %v, want %v", at, basis, ok, want)
	}
	if s := r.ModelHealthSnapshot(); len(s) != 1 || !s[0].RetryAt.Equal(want) {
		t.Fatalf("the doctor's snapshot must say when: %+v", s)
	}
}

// The same for a chat route's circuit, which this registry cannot read: its
// typed reject says when.
func TestUsageLimit1252_TheRetryWaitsForAChatRoute(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 23, 23, 9, 0, 0, time.UTC)}
	r := NewRegistry(Config{Health: agentCfg(), Enabled: true, Now: clk.now})
	want := clk.t.Add(time.Hour)
	at, _, ok := r.NextAdmission(&chat.ModelUnhealthyError{Route: "ollama_cloud", Model: "m1", State: "open", RetryAt: want})
	if !ok || !at.Equal(want) {
		t.Fatalf("got %v %v, want %v", at, ok, want)
	}
}

// GitHub #1252, found in review: the chat breaker rejects the agent circuit's
// probe while its own hold lasts. The abstention kept the permit, so the agent
// circuit stayed half-open and rejected the model until the daemon restarted.
func TestProbePermit1252_AProbeTheChatBreakerRejectsGivesItBack(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 23, 23, 9, 0, 0, time.UTC)}
	r := NewRegistry(Config{Health: agentCfg(), Enabled: true, Now: clk.now})
	for i := 0; i < 3; i++ {
		r.Record("m1", false, errors.New("PROVIDER_ERROR"))
	}
	clk.advance(agentCfg().OpenCooldown)
	_, probe, _ := r.Gate("m1")
	r.Record("m1", probe, errors.New("LLM call failed: MODEL_UNHEALTHY: circuit open"))
	if permitted, _, _ := r.Gate("m1"); permitted {
		t.Fatal("nothing was learned: the circuit waits another cooldown")
	}
	clk.advance(agentCfg().OpenCooldown)
	if permitted, probe, err := r.Gate("m1"); !permitted || !probe {
		t.Fatalf("after a cooldown the next caller must probe, got %v", err)
	}
}
