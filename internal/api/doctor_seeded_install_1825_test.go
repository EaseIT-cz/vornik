package api

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/pricing/upstream"
)

// GitHub #1825: `vornikctl doctor` ended with "7 issues found" on a healthy new
// install. Found at: e2e-lane, a clean VM.

// seededDoctor is the doctor over what the quickstart seeds: the configs tree
// with the installer's baseline, and the host config file with the values the
// script writes, after the setup guide stored a model key and turned chat on
// (without a key agent_llm_api_key is an ERROR, rightly). The checks that need a running daemon are not wired and say
// SKIPPED; the host checks run in vornikctl. Neither is examined here.
func seededDoctor(t *testing.T, model string) *DoctorHandlers {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "configs")
	require.NoError(t, os.CopyFS(dir, os.DirFS(shippedConfigsDir)))
	deploy := exec.Command("bash", "../../scripts/config-deploy.sh", root)
	deploy.Env = append(os.Environ(), "VORNIK_DEPLOY_REVISION=seeded-by-the-test")
	out, err := deploy.CombinedOutput()
	require.NoError(t, err, "%s", out)

	for k, v := range map[string]string{
		"POSTGRES_DB": "vornik", "POSTGRES_USER": "vornik",
		"VORNIK_DATABASE_PASSWORD": "9c41f7d20b8e4a6f93d5c7e81a2b6f04",
		"VORNIK_API_KEY":           "5be0a7c19d3f42868af1e6d7c2b9340f7e18d5a6c4b32f90",
		"VORNIK_DATA_DIR":          filepath.Join(root, "data"), "VORNIK_RUN_AS_USER": "1000:1000",
		"CHAT_ENDPOINT": "https://api.anthropic.com", "CHAT_MODEL": model, "VORNIK_CHAT_API_KEY": "model-key-3f8b1c6d9e2a4750",
		"AGENT_LLM_ENDPOINT": "http://host.containers.internal:8080/api/v1", "AGENT_LLM_MODEL": "",
		"VORNIK_AGENT_LLM_API_KEY": "", "VORNIK_EMBEDDING_API_KEY": "", "VORNIK_TELEGRAM_BOT_TOKEN": "",
	} {
		t.Setenv(k, v)
	}
	seed, err := os.ReadFile("../../deployments/podman/config/vornik.host.yaml")
	require.NoError(t, err)
	seed, _, err = config.SetYAMLKey(seed, "chat.enabled", true)
	require.NoError(t, err)
	path := filepath.Join(root, "config.yaml")
	require.NoError(t, os.WriteFile(path, seed, 0o600))
	cfg, err := config.LoadFromPath(path)
	require.NoError(t, err)

	db := sqlitetest.Memory(t)
	h := NewDoctorHandlers(db.DB)
	h.SetConfigDir(dir)
	h.SetConfigPath(path)
	h.SetPricingPath(filepath.Join(dir, "pricing.yaml"))
	h.SetServerConfig(cfg)
	h.sqlite = true // the report runs on SQLite, whatever the seed names
	h.SetServer(NewServer(WithLLMUsageRepository(sqlite.NewTaskLLMUsageRepository(db.DB)), WithBuildVersionFunc(func() string { return "2027.1.1" })))
	return h
}

func TestDoctor_SeededInstallReportsNoIssue_1825(t *testing.T) {
	// What a new install still reports, and why it is not silenced here. A
	// finding that goes away must leave this list; a new one fails the test.
	theOperatorsDecision := map[string]string{
		"agent_daemon_reach": "the seed names no default network; #1770 (2027.2) ships daemon-only",
		"retention_enabled":  "nothing is deleted until the operator chooses; GDPR design §4.9",
	}
	// Both are about files of this release, so they must have been examined.
	mustBeClean := []string{"workflow_md_shape", "role_prompt_sanity", "pricing_coverage", "pricing_drift", "config_template_drift", "config_secret_hygiene"}

	reported := map[string]bool{}
	status := map[string]string{}
	for _, c := range seededDoctor(t, "claude-opus-4-7").Report(t.Context()).Checks {
		status[c.Name] = c.Status
		if c.Status == "OK" || c.Status == "SKIPPED" {
			continue
		}
		// It counts this process's model calls, and other tests of the package
		// make some. A daemon that has just started has none.
		if c.Name == "model_template_refusals" {
			continue
		}
		reported[c.Name] = true
		if theOperatorsDecision[c.Name] == "" {
			t.Errorf("%s is %s on an unchanged install: %s\n%s", c.Name, c.Status, c.Message, strings.Join(c.Items, "\n"))
		}
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(theOperatorsDecision)), slices.Collect(maps.Keys(reported)))
	for _, name := range mustBeClean {
		require.Equal(t, "OK", status[name], name)
	}
}

// The Community export replaces this workflow, so its copy is checked too. In
// the Community repository configs/ already holds it.
func TestDoctor_CommunityWorkflowPassesTheShapeCheck_1825(t *testing.T) {
	b, err := os.ReadFile("../../scripts/public-ce-templates/trading.md")
	if os.IsNotExist(err) {
		t.Skip("the Community tree: configs/workflows/trading.md is this file")
	}
	require.NoError(t, err)
	dir := t.TempDir()
	writeAll(t, dir, map[string]string{"workflows/trading.md": string(b)})
	got := (&DoctorHandlers{configDir: dir}).checkWorkflowMDShape()
	require.Equal(t, "OK", got.Status, "%+v", got)
}

// A disputed price counts when the operator wrote it, not when Vornik ships it.
func TestPricingDrift_CountsOnlyAPriceTheOperatorChanged_1825(t *testing.T) {
	h := seededDoctor(t, "claude-opus-4-7")
	table, err := pricing.Load(h.pricingPath)
	require.NoError(t, err)
	ours := upstream.RatesFrom(table)["claude-opus-4-7"]
	snap := upstream.Snapshot{Models: map[string]*upstream.Entry{"claude-opus-4-7": {Input: ours.Input * 2, Output: ours.Output * 2}}}

	got := h.checkPricingDriftAgainst(t.Context(), snap)
	require.Equal(t, "OK", got.Status, "%+v", got)
	require.Contains(t, got.Message, "1 price(s) of models in use disagree", "the dispute is still said")
	require.Contains(t, strings.Join(got.Items, "\n"), "the price Vornik ships")

	// The operator's own edit.
	edited := `models:
  "claude-opus-4-7": { input: 0.01, output: 0.01 }
default: { input: 1.00, output: 3.00 }
`
	require.NoError(t, os.WriteFile(h.pricingPath, []byte(edited), 0o600))
	got = h.checkPricingDriftAgainst(t.Context(), snap)
	require.Equal(t, "WARNING", got.Status, "%+v", got)

	// No baseline: nothing shows who wrote the price, so it counts.
	require.NoError(t, os.RemoveAll(filepath.Join(h.configDir, ".templates")))
	require.Equal(t, "WARNING", h.checkPricingDriftAgainst(t.Context(), snap).Status)
}
