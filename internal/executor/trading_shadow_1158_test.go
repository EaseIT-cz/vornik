package executor

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reboundSPY puts the fixture's SPY above its SMA20 and SMA50, below SMA200.
func reboundSPY(e *Executor) {
	for _, a := range e.auditRepo.(*evidenceAuditRepo).entries {
		if strings.Contains(a.ToolInput, `"SPY"`) {
			a.ToolOutput = strings.Replace(a.ToolOutput, `"sma200":600`, `"sma200":750`, 1)
		}
	}
}

func TestEngineTakesARecoveryEntryAtHalfRisk_1158(t *testing.T) {
	pinSession(t, true)
	run := func(trial bool) []map[string]any {
		e, _, _ := engineExecutor(t, &fakeTools{}, 950)
		reboundSPY(e)
		p := e.workflows.(*MockWorkflowResolver).projects["trade"]
		p.Trading.Mode, p.Trading.Rules.RecoveryTrial = "paper", trial
		in := engineOutcome()
		v := e.tradingFloorParticipant(context.Background(), in)
		require.False(t, v.Refused, v.Reason)
		return proposals(t, in.ResultBytes)
	}
	require.Empty(t, run(false), "without the trial SPY below SMA200 blocks the open")
	props := run(true)
	require.Len(t, props, 1)
	entry, stop, qty := props[0]["limit_price"].(float64), props[0]["stop_loss_price"].(float64), props[0]["qty"].(float64)
	assert.LessOrEqual(t, qty*(entry-stop), 37.5, "half of the 75 dollar risk")
	assert.Contains(t, props[0]["rationale"], "recovery entry (#1158)")
}

func TestRecoveryTrialDoesNotAdmitAnAdd_1158(t *testing.T) {
	pinSession(t, true)
	e, _, _ := engineExecutor(t, &fakeTools{}, 950)
	p := e.workflows.(*MockWorkflowResolver).projects["trade"]
	p.Trading.Mode, p.Trading.Rules.RecoveryTrial = "paper", true
	in := addOutcome()
	calls := heldCalls()
	for i := range calls {
		if strings.Contains(calls[i].Input, `"SPY"`) {
			calls[i].Output = strings.Replace(calls[i].Output, `"sma200":600`, `"sma200":750`, 1)
		}
	}
	require.NoError(t, e.engineDecide(context.Background(), in, calls, p))
	status, gate := funnelGate(t, in.ResultBytes, "add")
	assert.Equal(t, "rejected", status)
	assert.Equal(t, "spy_regime", gate)
}
