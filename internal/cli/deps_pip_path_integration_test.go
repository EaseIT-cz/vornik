//go:build integration

package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1265: the pip mount set PATH to the packages' bin alone, which
// replaced the image's own PATH, so the entrypoint found neither dirname nor
// date and the agent exited 127. No test saw it: every one gave a PATH of its
// own. This one lets the runtime manager build the arguments and starts the
// real image with them. It also found that PATH named <tree>/bin, while pip
// --target writes a package's scripts to <tree>/lib/bin.
func TestIntegrationDepsInstall_PipProjectAgentStarts(t *testing.T) {
	img := agentImage(t)
	wheels := t.TempDir()
	sum := tinyWheel(t, wheels)
	in := integrationInput(t, img, "vorniktiny==1.0 \\\n    --hash=sha256:"+sum+"\n")
	in.Wheelhouse = wheels
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var out bytes.Buffer
	if err := runDepsInstall(ctx, in, execRunner, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	store := projectdeps.NewStore(in.CacheDir)
	mount := projectdeps.NewResolver(store, "").Plan(in.ProjectRoot, in.Entries)[0].Mount(store)

	m, err := runtime.New(runtime.WithUserNSMode("keep-id"))
	if err != nil {
		t.Fatalf("runtime.New: %v", err)
	}
	scratch := t.TempDir()
	config := &runtime.ContainerConfig{
		Image: img, ProjectID: "it-1265", Role: "coder",
		TaskID:   "pip-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		InputDir: filepath.Join(scratch, "input"), OutputDir: filepath.Join(scratch, "output"),
		WorkspaceDir:     filepath.Join(scratch, "workspace"),
		EnvVars:          map[string]string{"VORNIK_LLM_ENDPOINT": "http://127.0.0.1:1", "VORNIK_LLM_MODEL": "noop"},
		DependencyMounts: []projectdeps.Mount{mount},
		Network:          "none",
	}
	for _, d := range []string{config.InputDir, config.OutputDir, config.WorkspaceDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A cancelled task: the entrypoint reads it, writes result.json and stops
	// before any model call.
	for name, body := range map[string]string{
		"task.json": `{"taskId":"t","swarm":{"role":"coder"},"workflow":{"stepId":"s"},"context":{"prompt":"noop"}}`,
		"CANCEL":    "1",
	} {
		if err := os.WriteFile(filepath.Join(config.InputDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// The image's own entrypoint, started as the daemon starts it.
	id, err := m.StartContainer(ctx, config)
	if err != nil {
		t.Fatalf("StartContainer: %v", err)
	}
	t.Cleanup(func() { _ = m.RemoveContainer(context.Background(), id, true) })
	code, err := m.WaitForExit(ctx, id, 2*time.Minute)
	logs, _ := m.Logs(context.Background(), id, 50)
	if err != nil {
		t.Fatalf("WaitForExit: %v\n%s", err, logs)
	}
	result, err := os.ReadFile(filepath.Join(config.OutputDir, "result.json"))
	if err != nil || !strings.Contains(string(result), "CANCELLED") {
		t.Errorf("the agent of a pip project did not start (exit %d): result.json = %q, %v\n%s", code, result, err, logs)
	}

	// The same arguments with a shell for the entrypoint: the packages' script,
	// the image's own tools and its Go toolchain all resolve.
	args, err := m.RunArgsForTest(ctx, config, "keep-id")
	if err != nil {
		t.Fatalf("RunArgsForTest: %v", err)
	}
	probe := make([]string, 0, len(args)+4)
	for _, a := range args[:len(args)-1] {
		if a == "--detach" {
			a = "--rm"
		}
		probe = append(probe, a)
	}
	probe = append(probe, "--entrypoint", "/bin/bash", img, "-c", "vorniktiny && command -v vorniktiny dirname go")
	got, err := exec.CommandContext(ctx, "podman", probe...).CombinedOutput()
	want := "42\n/app/deps/pip/lib/bin/vorniktiny\n/usr/bin/dirname\n/usr/local/go/bin/go"
	if err != nil || strings.TrimSpace(string(got)) != want {
		t.Errorf("tools under the runtime's own arguments: %v\n%s\nwant:\n%s", err, got, want)
	}
}
