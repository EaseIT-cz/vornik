package executor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// A resume that names an approval step releases that step only. The journey
// TestARepeatedApprovalApprovesNoOtherStep shows it on a real daemon; this
// table holds every pair, and that a refusal changes nothing (GitHub #1505).
func TestResumeSeen1505(t *testing.T) {
	for name, c := range map[string]struct {
		snapshot, seen, since, refused string
	}{
		"the step that waits":               {`{"approvalPendingStep":"pay"}`, "pay", "", ""},
		"another step waits":                {`{"approvalPendingStep":"pay"}`, "read", "", `now waits for the approval of step "pay"`},
		"none was seen and one waits":       {`{"approvalPendingStep":"pay"}`, "", "", `now waits for the approval of step "pay"`},
		"one was seen and none waits":       {`{"pausedReason":"operator"}`, "pay", "", `"pay" is not waiting any more`},
		"the wait that was seen":            {`{"approvalPendingStep":"pay","approvalPendingSince":"T1"}`, "pay", "T1", ""},
		"the step waits anew":               {`{"approvalPendingStep":"pay","approvalPendingSince":"T2"}`, "pay", "T1", `waits for the approval of step "pay" again`},
		"the caller names no time":          {`{"approvalPendingStep":"pay","approvalPendingSince":"T2"}`, "pay", "", ""},
		"an operator's pause, seen as such": {`{"pausedReason":"operator"}`, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, er, _, tr := setup()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			e.mu.Lock()
			e.ctx, e.cancel = ctx, cancel
			e.mu.Unlock()
			tr.AddTask(&persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusPending, CreatedAt: time.Now()})
			require.NoError(t, er.Create(ctx, &persistence.Execution{ID: "e1", TaskID: "t1", Status: persistence.ExecutionStatusPaused, StateSnapshot: []byte(c.snapshot)}))
			_, err := e.ResumeSeen("t1", c.seen, c.since)
			if c.refused == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrResumeRefused)
			require.ErrorContains(t, err, c.refused)
			got, err := er.Get(context.Background(), "e1")
			require.NoError(t, err)
			require.Equal(t, persistence.ExecutionStatusPaused, got.Status)
			require.JSONEq(t, c.snapshot, string(got.StateSnapshot))
		})
	}
}
