package api

// GitHub #944: `vornikctl doctor` on a new install listed findings its owner
// could not act on: warnings about files Vornik ships, prices of models the
// install does not use, and a judge no repair was waiting for.
// Found at: e2e-lane, a new install in a VM. Tested at the checks, over the
// shipped files where the finding was about one; CI installs no VM.

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/pricing/upstream"
)

func TestDoctor944_ShippedFilesRaiseNoFinding(t *testing.T) {
	h := &DoctorHandlers{configDir: shippedConfigsDir}
	for _, item := range h.checkWorkflowMDShape().Items {
		// issue-triage.md: found on a fresh package install, 2026-12-26.
		if strings.HasPrefix(item, "ibkr-trading-v2.md:") || strings.HasPrefix(item, "issue-triage.md:") {
			t.Errorf("workflow_md_shape: %s", item)
		}
	}
	for _, item := range h.checkRolePromptSanity().Items {
		if strings.HasPrefix(item, "assistant-swarm/lead:") {
			t.Errorf("role_prompt_sanity: %s", item)
		}
	}
}

func usageDB(t *testing.T, stmts ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1) // :memory: is per-connection
	t.Cleanup(func() { _ = db.Close() })
	for _, s := range stmts {
		_, err = db.Exec(s)
		require.NoError(t, err)
	}
	return db
}

func TestDoctor944_PriceDriftWarnsOnlyForModelsInUse(t *testing.T) {
	const table = `CREATE TABLE task_llm_usage (id TEXT, model TEXT NOT NULL, recorded_at TEXT NOT NULL)`
	snap := upstream.Snapshot{Models: map[string]*upstream.Entry{"far-model": {Input: 2, Output: 8}}}
	check := func(db *sql.DB, refs map[string]string) DoctorCheck {
		h := driftFixture(t, map[string][2]float64{"far-model": {1, 4}})
		for _, d := range []string{"projects", "swarms", "workflows"} {
			require.NoError(t, os.MkdirAll(filepath.Join(h.configDir, d), 0o755))
		}
		h.db, h.modelRefs = db, refs
		return h.checkPricingDriftAgainst(t.Context(), snap)
	}

	got := check(usageDB(t, table), nil)
	require.Equal(t, "OK", got.Status, got.Message)
	require.Contains(t, got.Message, "1 other price(s) disagree", "the disagreement is still counted")
	require.Contains(t, strings.Join(got.Items, "\n"), "far-model", "and still listed")

	got = check(usageDB(t, table), map[string]string{"chat.model": "far-model"})
	require.Equal(t, "WARNING", got.Status, "a model the configuration names")
	require.Contains(t, strings.Join(got.Items, "\n"), "pricing.yaml", "the finding says where to correct it")

	got = check(usageDB(t, table, `INSERT INTO task_llm_usage VALUES ('1', 'far-model', strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-1 day'))`), nil)
	require.Equal(t, "WARNING", got.Status, "a model only a client of the chat proxy called")

	require.Equal(t, "WARNING", check(usageDB(t), nil).Status, "the ledger cannot be read")
}

func TestDoctor944_HealingJudgeWarnsWhenARepairIsWaiting(t *testing.T) {
	for _, tc := range []struct {
		name string
		open bool
		err  error
		want string
	}{
		{"no trigger", false, nil, "SKIPPED"},
		{"an open trigger", true, nil, "WARNING"},
		{"unknown", false, errors.New("db down"), "WARNING"},
	} {
		h := &DoctorHandlers{}
		h.SetHealingJudge(func() (bool, string) { return true, "same family" })
		h.SetHealingTriggers(func(context.Context) (bool, error) { return tc.open, tc.err })
		got := h.checkHealingJudgeFamily(t.Context())
		if got.Status != tc.want || !strings.Contains(got.Message, "config_assistant.judge_model") {
			t.Errorf("%s: %+v, want %s and the setting named", tc.name, got, tc.want)
		}
	}
}

func TestDoctor944_RetentionNamesTheFilesAndTheSteps(t *testing.T) {
	h := &DoctorHandlers{retentionKnown: true, configDir: "/c/configs", configPath: "/c/config.yaml"}
	got := h.checkRetentionEnabled()
	require.Equal(t, "WARNING", got.Status, "keeping personal data for ever stays a finding")
	for _, want := range []string{"/c/configs/retention-recommended.yaml", "/c/config.yaml", "restart", "Art 5(1)(e)"} {
		require.Contains(t, got.Message, want)
	}
}
