package service

// GitHub #1691: the intent judge stored the raw arguments of every checked chat
// tool call in intent_verdicts, the one store of tool arguments without a
// redaction seam. A key in a call was masked in the audits and readable here.
// Found at: review; observed at integration (the stored row), so the wiring is
// tested over real SQLite.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/persistence"
)

const awsKey1691 = "AKIAZ7QX4M2N8P5R3T6V"

func storedVerdict1691(t *testing.T, c *Container) *persistence.IntentVerdict {
	t.Helper()
	ctx := context.Background()
	v := &persistence.IntentVerdict{ID: "iv1", ProjectID: "p", ToolName: "http_request",
		ToolArgs:      `{"url":"https://x.test/?k=` + awsKey1691 + `","password":"hunter2","n":1}`,
		HeuristicRisk: "medium", HeuristicRecommendation: "review", FinalRisk: "medium", FinalRecommendation: "review",
		CreatedAt: time.Now().UTC()}
	require.NoError(t, c.repos.IntentVerdicts.Insert(ctx, v))
	reason := "the call sends " + awsKey1691
	v.LLMReasoning = &reason
	require.NoError(t, c.repos.IntentVerdicts.UpdateLLMRefinement(ctx, v))
	rows, err := c.repos.IntentVerdicts.ListRecent(ctx, "p", 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].LLMReasoning)
	return rows[0]
}

func TestIntentVerdictSeam1691_TheStoredRowHoldsNoSecret(t *testing.T) {
	c := contentSeamContainer(t, true)
	c.initToolAuditRedaction()
	got := storedVerdict1691(t, c)
	require.NotContains(t, got.ToolArgs, awsKey1691)
	require.NotContains(t, got.ToolArgs, "hunter2", "a value under a secret-named key")
	require.Contains(t, got.ToolArgs, "https://x.test/", "the rest of the call stays readable")
	require.NotContains(t, *got.LLMReasoning, awsKey1691)

	_, stores := c.redactionSeamsState()
	require.Contains(t, stores, auditredact.StoreIntentVerdicts)
	require.Equal(t, int64(2), c.auditRedactMetrics.SeamTotals()[auditredact.StoreIntentVerdicts].Redacted)
}

func TestIntentVerdictSeam1691_BypassedCountedAndUpgraded(t *testing.T) {
	c := contentSeamContainer(t, false)
	c.initToolAuditRedaction()
	require.Contains(t, storedVerdict1691(t, c).ToolArgs, awsKey1691, "scanning is off")
	require.Equal(t, int64(2), c.auditRedactMetrics.SeamTotals()[auditredact.StoreIntentVerdicts].Skipped)
	off := c.repos.IntentVerdicts.(*auditredact.IntentVerdicts)
	require.Equal(t, auditredact.ReasonSecretsDisabled, off.BypassReason())

	c.Config.Secrets.Enabled = true
	c.initToolAuditRedaction()
	on := c.repos.IntentVerdicts.(*auditredact.IntentVerdicts)
	require.Equal(t, auditredact.ReasonNone, on.BypassReason())
	_, nested := on.Inner().(*auditredact.IntentVerdicts)
	require.False(t, nested, "the upgrade nested the seam over the bypass")
	c.initToolAuditRedaction()
	require.Same(t, on, c.repos.IntentVerdicts.(*auditredact.IntentVerdicts))
}
