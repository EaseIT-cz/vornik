package executor

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/persistence"
)

// TestLogGateTrace_EmptyTraceAndNoErrorIsNoop — silent on empty
// inputs so the executor's gate path doesn't spam a warn line for
// every gate-less step.
func TestLogGateTrace_EmptyTraceAndNoErrorIsNoop(t *testing.T) {
	e := &Executor{logger: zerolog.Nop()}
	task := &persistence.Task{ID: "t1"}
	exec := &persistence.Execution{ID: "e1"}
	assert.NotPanics(t, func() {
		e.logGateTrace(context.Background(), task, exec, "step-1", GateEvalTrace{}, nil, "")
	})
}

// TestLogGateTrace_SuccessLevelInfo — matched gate logs at Info.
func TestLogGateTrace_SuccessLevelInfo(t *testing.T) {
	e := &Executor{logger: zerolog.Nop()}
	task := &persistence.Task{ID: "t1"}
	exec := &persistence.Execution{ID: "e1"}
	trace := GateEvalTrace{
		RawPreview: `{"score":0.9}`,
		Entries: []GateEvalEntry{
			{Condition: "score>0.5", Target: "approved", Matched: true,
				Observed: 0.9, Wanted: 0.5, Found: true},
		},
	}
	assert.NotPanics(t, func() {
		e.logGateTrace(context.Background(), task, exec, "step-1", trace, nil, "approved")
	})
}

// TestLogGateTrace_FailureLevelWarn — unmatched gate (err != nil)
// logs at Warn with "gate_failed".
func TestLogGateTrace_FailureLevelWarn(t *testing.T) {
	e := &Executor{logger: zerolog.Nop()}
	task := &persistence.Task{ID: "t1"}
	exec := &persistence.Execution{ID: "e1"}
	trace := GateEvalTrace{
		RawPreview: `{"score":0.1}`,
		Entries: []GateEvalEntry{
			{Condition: "score>0.5", Target: "approved", Matched: false,
				Observed: 0.1, Wanted: 0.5, Found: true},
			{Condition: "bogus", Err: "bad condition syntax"},
			// Entry with Found=false and no Err → "observed_missing" path.
			{Condition: "missing>0", Target: "fail", Found: false},
		},
	}
	assert.NotPanics(t, func() {
		e.logGateTrace(context.Background(), task, exec, "step-1", trace, errors.New("no gate matched"), "")
	})
}

// TestLogGateTrace_OnlyErrorWithoutEntries — error without entries
// still logs the gate_failed line.
func TestLogGateTrace_OnlyErrorWithoutEntries(t *testing.T) {
	e := &Executor{logger: zerolog.Nop()}
	task := &persistence.Task{ID: "t1"}
	exec := &persistence.Execution{ID: "e1"}
	assert.NotPanics(t, func() {
		e.logGateTrace(context.Background(), task, exec, "step-1", GateEvalTrace{}, errors.New("evaluator init failed"), "")
	})
}

// GitHub #1542: every gate wrote 300 bytes of the step's result into the log at
// INFO, matched or not.
func TestLogGateTrace_LogsNoResultText(t *testing.T) {
	var logged bytes.Buffer
	e := &Executor{logger: zerolog.New(&logged)}
	const text = "Marketa wrote that her appointment moved to Friday"
	e.logGateTrace(context.Background(), &persistence.Task{ID: "t1"}, &persistence.Execution{ID: "e1"}, "step-1", GateEvalTrace{
		RawPreview: `{"verdict":"approved","note":"` + text + `"}`,
		Entries: []GateEvalEntry{
			{Condition: "note == ok", Observed: text, Wanted: "ok", Found: true},
			{Condition: "verdict == approved", Target: "next", Matched: true, Observed: "approved", Wanted: "approved", Found: true},
		},
	}, nil, "next")
	assert.NotContains(t, logged.String(), "Marketa")
	assert.Contains(t, logged.String(), `"observed":"approved"`)
}
