package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1311: off by default; a project can add it and cannot take it away.
func TestTaintIncludesSubtasks1311(t *testing.T) {
	c := &Container{Config: config.DefaultConfig(), Registry: registry.New()}
	require.False(t, c.taintIncludesSubtasks("p"))
	c.Registry = loadTaintProjects1311(t)
	for _, tc := range []struct {
		daemon  bool
		project string
		want    bool
	}{{false, "silent", false}, {false, "off", false}, {false, "on", true}, {true, "silent", true}, {true, "off", true}, {true, "on", true}} {
		c.Config.TaintLineage.IncludeSubtasks = tc.daemon
		require.Equal(t, tc.want, c.taintIncludesSubtasks(tc.project), "%+v", tc)
	}
}

func loadTaintProjects1311(t *testing.T) *registry.Registry {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"swarms/s1.md":    "---\nswarmId: s1\nroles:\n  - name: r\n    runtime:\n      image: localhost/r:test\n---\n",
		"workflows/w1.md": "---\nworkflowId: w1\nentrypoint: run\nsteps:\n  run:\n    type: agent\n    role: r\n    prompt: x\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
	}
	for id, taint := range map[string]string{"silent": "", "off": "taint_lineage:\n  include_subtasks: false\n", "on": "taint_lineage:\n  include_subtasks: true\n"} {
		files["projects/"+id+".yaml"] = "projectId: \"" + id + "\"\ndisplayName: P\nswarmId: s1\ndefaultWorkflowId: w1\n" + taint
	}
	for name, body := range files {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	return reg
}
