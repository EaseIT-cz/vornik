package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1306: all five roles of the first mission ran one model, and nothing said so.
func TestDoctor_IndependentCheckers1306(t *testing.T) {
	role := func(name, model, fallback string) string {
		return "  - name: " + name + "\n    model: \"" + model + "\"\n    modelFallback: \"" + fallback + "\"\n    runtime:\n      image: x\n"
	}
	for name, tc := range map[string]struct {
		roles, status string
		says          []string
		of            string
	}{
		"one family":             {role("a", "glimmer-1.5-30b", "") + role("b", "glimmer-1.5-30b", ""), "WARNING", []string{"step review checks fix", "both meta"}, "fix"},
		"two families":           {role("a", "glimmer-1.5-30b", "") + role("b", "qwen4-35b-a3b", ""), "OK", nil, "fix"},
		"the author's fallback":  {role("a", "glimmer-1.5-30b", "qwen3.6:35b") + role("b", "qwen4-35b-a3b", ""), "WARNING", []string{"both alibaba"}, "fix"},
		"an unknown model":       {role("a", "glimmer-1.5-30b", "") + role("b", "house-model", ""), "WARNING", []string{"is not known"}, "fix"},
		"no model is the set-up": {role("a", "", "") + role("b", "glm-5.3-flash", ""), "WARNING", []string{"both zhipu"}, "fix"},
		"no model anywhere":      {role("a", "", "") + role("b", "qwen4-35b-a3b", ""), "WARNING", []string{"names no model"}, "fix"},
		"the swarm lacks a role": {role("a", "glimmer-1.5-30b", ""), "OK", nil, "fix"},
		"no step has the key":    {role("a", "glimmer-1.5-30b", "") + role("b", "glimmer-1.5-30b", ""), "OK", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(rel, text string) {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o600))
			}
			of := ""
			if tc.of != "" {
				of = "    independent_of: [" + tc.of + "]\n"
			}
			write("swarms/s.md", "---\nswarmId: s\nleadRole: a\nroles:\n"+tc.roles+"---\n")
			write("workflows/w.md", "---\nworkflowId: w\nentrypoint: fix\nsteps:\n  fix:\n    type: agent\n    role: a\n    prompt: x\n    on_success: review\n"+
				"  review:\n    type: agent\n    role: b\n    prompt: x\n"+of+"    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
			write("workflows/solo.md", "---\nworkflowId: solo\nentrypoint: fix\nsteps:\n  fix:\n    type: agent\n    role: a\n    prompt: x\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
			for _, p := range []string{"p1", "p2"} { // one swarm, counted once
				write("projects/"+p+".yaml", "projectId: "+p+"\nswarmId: s\ndefaultWorkflowId: solo\n")
			}
			reg := registry.New()
			require.NoError(t, reg.Load(dir))
			require.NotNil(t, reg.GetWorkflow("w"))
			h := NewDoctorHandlers(nil)
			require.Equal(t, "SKIPPED", h.checkIndependentCheckers().Status, "not wired")
			setup := "glm-5.3"
			if name == "no model anywhere" {
				setup = ""
			}
			h.SetLiveRegistry(reg, func() string { return setup })
			got := h.checkIndependentCheckers()
			require.Equal(t, tc.status, got.Status, "%+v", got)
			for _, s := range tc.says {
				require.Contains(t, strings.Join(got.Items, "\n"), s)
			}
			says := "1 pairs of steps compared"
			if name == "the swarm lacks a role" || tc.of == "" {
				says = "nothing to compare" // examined and empty is OK, not SKIPPED (doctor-skipped design, section 3)
			}
			require.Contains(t, got.Message, says)
		})
	}
}
