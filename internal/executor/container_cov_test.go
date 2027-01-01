package executor

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/registry"
)

// NOTE (deliberately uncovered, container.go): executeAgentStep, startContainer, runVerifiers, and
// runHallucinationDetector drive real podman / git / network and
// have no fake seam reachable from a unit test, so they are not
// exercised here. Only the PURE helpers below are covered.

// TestContainerCov_InjectBudgetEnv_MonthlyOverspentClamps covers the
// monthly remaining<0 clamp branch (the daily clamp is covered
// elsewhere; this pins the monthly arm).
func TestContainerCov_InjectBudgetEnv_MonthlyOverspentClamps(t *testing.T) {
	proj := &registry.Project{
		ID:     "p1",
		Budget: registry.ProjectBudget{MonthlyHardUSD: 50},
	}
	repo := &stubBudgetRepo{monthly: 80} // over the monthly cap
	env := map[string]string{}

	_, err := injectBudgetEnv(context.Background(), env, repo, proj, midMonth)
	require.NoError(t, err)
	assert.Equal(t, "0.0000", env["VORNIK_BUDGET_MONTHLY_REMAINING_USD"],
		"monthly remaining must clamp to 0 when overspent")
	_, hasD := env["VORNIK_BUDGET_DAILY_REMAINING_USD"]
	assert.False(t, hasD, "no daily cap → no daily env var")
}

// A mint that "succeeds" with an empty key is a refusal, and the static key is
// blanked rather than kept (audit 2026-10-12, #352).
func TestContainerCov_InjectPerTaskKey_EmptyKeyIsFailure(t *testing.T) {
	e := &Executor{apiKeyMinter: &stubAPIKeyMinter{}, logger: zerolog.Nop()}
	env := map[string]string{"VORNIK_API_KEY": "static"}
	ok, err := e.injectPerTaskKey(context.Background(), "proj", "t1", env)
	assert.False(t, ok, "an empty minted key must be treated as a failure")
	assert.Error(t, err, "an empty minted key refuses the start")
	assert.Empty(t, env["VORNIK_API_KEY"], "the static key must not survive a refused mint")
}

// TestContainerCov_ResolveStagingSrc_EvalSymlinksFallbackAccept
// covers the EvalSymlinks-fails fallback that still ACCEPTS: a
// not-yet-existing file beneath an allowed root. EvalSymlinks errors
// (no such file) so the code clean-falls-back to the abs path, which
// still passes pathUnderAny.
func TestContainerCov_ResolveStagingSrc_EvalSymlinksFallbackAccept(t *testing.T) {
	root := t.TempDir()
	resolvedRoot, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)
	// A path under the root that does not exist on disk yet.
	candidate := filepath.Join(resolvedRoot, "subdir", "not-created-yet.txt")
	got, ok := resolveStagingSrc(candidate, []string{resolvedRoot})
	if !ok {
		t.Fatalf("non-existent path under an allowed root should accept via the clean-fallback, got reject")
	}
	if got != filepath.Clean(candidate) {
		t.Errorf("expected clean(abs) fallback path %q, got %q", filepath.Clean(candidate), got)
	}
}

// TestContainerCov_ResolveStagingSrc_RelativeUnderCWDRejected covers
// the relative-path-made-absolute branch: a bare relative path is
// resolved against CWD, then rejected because CWD isn't an allowed
// root. (Pre-audit this walked straight through.)
func TestContainerCov_ResolveStagingSrc_RelativeRejected(t *testing.T) {
	root := t.TempDir()
	resolved, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)
	if _, ok := resolveStagingSrc("relative/path.txt", []string{resolved}); ok {
		t.Error("a relative path resolved against CWD must be rejected (CWD is not an allowed root)")
	}
}
