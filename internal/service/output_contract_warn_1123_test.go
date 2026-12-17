package service

// GitHub #1123: the daemon logs each unmeetable output contract at start
// and after a reload, with the doctor's text.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/registry"
)

func TestWarnOutputContracts1123_LogsEachViolation(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"projects", "swarms", "workflows"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, body string) {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("swarms/s.md", "---\nswarmId: s\nroles:\n  - name: publisher\n    runtime:\n      image: test-image\n    permissions:\n      allowedTools: [file_read]\n---\n")
	write("workflows/pub.md", "---\nworkflowId: pub\nentrypoint: go\nsteps:\n  go:\n    type: agent\n    role: publisher\n    prompt: \"Go.\"\n    require_output_glob: \"artifacts/out/x.md\"\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
	write("projects/p.yaml", "projectId: p\ndisplayName: P\nswarmId: s\ndefaultWorkflowId: pub\ndefaultPriority: 50\n")
	reg := registry.New()
	if err := reg.Load(root); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	c := &Container{Registry: reg, Logger: zerolog.New(&buf)}
	c.warnOutputContracts()
	if n := strings.Count(buf.String(), "require_output_glob needs a file"); n != 1 {
		t.Fatalf("logged %d lines:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), `"level":"warn"`) {
		t.Fatalf("not at warn:\n%s", buf.String())
	}
}
