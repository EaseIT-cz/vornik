package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"vornik.io/vornik/internal/benchlearning"
)

// GitHub #1062 E (agent-quality benchmark design, amendment 2026-12-10
// #1062 E): POST /api/v1/admin/bench/instinct-tick drives one instinct tick
// on a bench arm with bench.learning.instinct_every > 0.

func TestBenchInstinctTick_Guards_1062(t *testing.T) {
	if w := call809((&Server{}).AdminBenchInstinctTick, http.MethodPost, ``); w.Code != http.StatusNotFound {
		t.Fatalf("not a bench: %d", w.Code)
	}
	off, _ := benchServer809(t, false, false)
	if w := call809(off.AdminBenchInstinctTick, http.MethodPost, ``); w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte("INSTINCT_TICK_OFF")) {
		t.Fatalf("instinct_every 0: %d %s", w.Code, w.Body.String())
	}

	s, _ := benchServer809(t, false, false)
	s.benchConfig.Learning.InstinctEvery = 5
	if w := call809(s.AdminBenchInstinctTick, http.MethodPost, ``); w.Code != http.StatusServiceUnavailable || !bytes.Contains(w.Body.Bytes(), []byte("WORKER_NOT_RUNNING")) {
		t.Fatalf("no ticker wired: %d %s", w.Code, w.Body.String())
	}
	for code, err := range map[string]error{"WORKER_NOT_RUNNING": benchlearning.ErrWorkerNotRunning, "NOT_LEADER": benchlearning.ErrNotLeader} {
		e := err
		s.benchInstinctTicker = func(context.Context) (benchlearning.TickReport, error) { return benchlearning.TickReport{}, e }
		if w := call809(s.AdminBenchInstinctTick, http.MethodPost, ``); w.Code != http.StatusServiceUnavailable || !bytes.Contains(w.Body.Bytes(), []byte(code)) {
			t.Fatalf("%s: %d %s", code, w.Code, w.Body.String())
		}
	}
	// A freeze that lands between the route's check and the tick: the
	// worker reports Ran false, and the route still answers the freeze's 409.
	s.benchInstinctTicker = func(context.Context) (benchlearning.TickReport, error) {
		return benchlearning.TickReport{Ran: false}, nil
	}
	if w := call809(s.AdminBenchInstinctTick, http.MethodPost, ``); w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte("LEARNING_FROZEN")) {
		t.Fatalf("a skipped tick: %d %s", w.Code, w.Body.String())
	}
}

func TestBenchInstinctTick_RunsAndReports_1062(t *testing.T) {
	s, _ := benchServer809(t, false, false)
	s.benchConfig.Learning.InstinctEvery = 5
	calls := 0
	s.benchInstinctTicker = func(context.Context) (benchlearning.TickReport, error) {
		calls++
		return benchlearning.TickReport{Ran: true, OutcomesScanned: 774, Applied: 3, EvidenceAdded: 2, Distilled: 1, WindowCapped: false, DurationMS: 1200}, nil
	}
	w := call809(s.AdminBenchInstinctTick, http.MethodPost, ``)
	if w.Code != http.StatusOK || calls != 1 {
		t.Fatalf("tick: %d %s (%d calls)", w.Code, w.Body.String(), calls)
	}
	var got benchlearning.TickReport
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.OutcomesScanned != 774 || got.Distilled != 1 || !got.Ran {
		t.Fatalf("report %s (%v)", w.Body.String(), err)
	}
	// After the freeze, the route refuses before calling the worker.
	if w := call809(s.AdminBenchFreeze, http.MethodPost, ``); w.Code != http.StatusOK {
		t.Fatalf("freeze: %d", w.Code)
	}
	if w := call809(s.AdminBenchInstinctTick, http.MethodPost, ``); w.Code != http.StatusConflict || calls != 1 {
		t.Fatalf("after the freeze: %d (%d calls), want 409 and no call", w.Code, calls)
	}
}

func TestBenchLearnedState_ReportsInstinctEveryOutsideTheHash_1062(t *testing.T) {
	s, _ := benchServer809(t, false, false)
	read := func() benchLearnedState {
		var st benchLearnedState
		w := call809(s.AdminBenchLearnedState, http.MethodGet, ``)
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	before := read()
	s.benchConfig.Learning.InstinctEvery = 5
	after := read()
	if after.InstinctEvery != 5 || before.SHA256 != after.SHA256 {
		t.Fatalf("instinct_every %d, hash %s -> %s: want 5 and the same hash", after.InstinctEvery, before.SHA256, after.SHA256)
	}
}
