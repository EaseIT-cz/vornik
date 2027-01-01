package runtime

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/projectdeps"
)

func TestWithDependencyEnvLeavesAManifestlessProjectAlone(t *testing.T) {
	// The common case. A project with no manifest gets no mount and NO
	// injection at all — not an empty variable, not a path that does not
	// exist (design §5.4).
	cfg := &ContainerConfig{EnvVars: map[string]string{"PATH": "/usr/bin", "FOO": "bar"}}
	got := withDependencyEnv(cfg)

	if len(got) != 2 || got["PATH"] != "/usr/bin" || got["FOO"] != "bar" {
		t.Fatalf("withDependencyEnv() = %v, want the config's own env unchanged", got)
	}
	if _, ok := got["PYTHONPATH"]; ok {
		t.Fatalf("withDependencyEnv() injected PYTHONPATH with no mounts: %v", got)
	}
}

func TestWithDependencyEnvInjectsWithoutMutatingTheConfig(t *testing.T) {
	env := map[string]string{"PATH": "/usr/bin"}
	cfg := &ContainerConfig{
		EnvVars:          env,
		DependencyMounts: []projectdeps.Mount{{Ecosystem: projectdeps.EcosystemPip, HostPath: "/host/pip-abc"}},
	}

	got := withDependencyEnv(cfg)
	if got["PYTHONPATH"] == "" {
		t.Fatalf("withDependencyEnv() = %v, want PYTHONPATH", got)
	}
	if !strings.HasPrefix(got["PATH"], projectdeps.ContainerDepsRoot+"/pip/lib/bin:") {
		t.Fatalf("PATH = %q, want the mount's bin dir prepended", got["PATH"])
	}
	if !strings.HasSuffix(got["PATH"], "/usr/bin") {
		t.Fatalf("PATH = %q, want the image's PATH preserved behind it", got["PATH"])
	}
	// The config's map is reused across retries of the same step; writing
	// into it would compound the PATH prefix on every attempt.
	if env["PATH"] != "/usr/bin" {
		t.Fatalf("the caller's env was mutated: PATH = %q", env["PATH"])
	}
	if _, ok := env["PYTHONPATH"]; ok {
		t.Fatal("the caller's env gained PYTHONPATH")
	}
}

func TestDependencyMountsAreBoundReadOnly(t *testing.T) {
	m := &Manager{}
	cfg := &ContainerConfig{
		Image:        "vornik-agent:test",
		WorkspaceDir: t.TempDir(),
		DependencyMounts: []projectdeps.Mount{
			{Ecosystem: projectdeps.EcosystemPip, HostPath: "/host/deps/pip-linux-amd64-abc"},
		},
	}
	args := m.buildPreImageArgs(cfg)

	var spec string
	for i, a := range args {
		if a == "--volume" && i+1 < len(args) && strings.Contains(args[i+1], "/host/deps/") {
			spec = args[i+1]
		}
	}
	if spec == "" {
		t.Fatalf("no dependency volume in argv: %v", args)
	}
	if !strings.HasSuffix(spec, ":ro,z") {
		// A writable cache lets one task's failed install corrupt
		// another task's dependencies, and the corruption presents as a
		// test failure in an unrelated project.
		t.Fatalf("volume = %q, want read-only with a shared label", spec)
	}
	if !strings.Contains(spec, projectdeps.ContainerDepsRoot+"/pip") {
		t.Fatalf("volume = %q, want it mounted under %s", spec, projectdeps.ContainerDepsRoot)
	}
}

func TestDependencyEnvReachesTheContainerArgv(t *testing.T) {
	m := &Manager{}
	cfg := &ContainerConfig{
		Image:            "vornik-agent:test",
		WorkspaceDir:     t.TempDir(),
		EnvVars:          map[string]string{"PATH": "/usr/local/bin"},
		DependencyMounts: []projectdeps.Mount{{Ecosystem: projectdeps.EcosystemPip, HostPath: "/host/deps/pip-abc"}},
	}
	args := m.buildPreImageArgs(cfg)

	var sawPythonPath, sawPath bool
	for i, a := range args {
		if a != "--env" || i+1 >= len(args) {
			continue
		}
		switch {
		case strings.HasPrefix(args[i+1], "PYTHONPATH="):
			sawPythonPath = true
			// The tree ROOT must be importable, or `site` never finds
			// sitecustomize.py and .pth wiring silently does not run.
			if !strings.Contains(args[i+1], "PYTHONPATH="+projectdeps.ContainerDepsRoot+"/pip"+string(os.PathListSeparator)) {
				t.Fatalf("PYTHONPATH = %q, want the tree root first", args[i+1])
			}
		case strings.HasPrefix(args[i+1], "PATH="):
			sawPath = true
			if !strings.HasSuffix(args[i+1], "/usr/local/bin") {
				t.Fatalf("PATH = %q, want the image's PATH preserved", args[i+1])
			}
		}
	}
	if !sawPythonPath || !sawPath {
		t.Fatalf("argv missing dependency env (PYTHONPATH=%v PATH=%v): %v", sawPythonPath, sawPath, args)
	}
}

// GitHub #1265: --env PATH replaces the image's PATH, so a pip mount puts its
// scripts in front of the image's own value, read from the image, unless the
// role sets one. When it cannot be read there is no PATH at all: the agent then
// starts with the image's.
func TestRunArgs_PipScriptsGoInFrontOfTheImagePath(t *testing.T) {
	const imagePath = "/usr/local/go/bin:/usr/bin:/bin"
	const scripts = "/app/deps/pip/lib/bin:"
	inspected := `["GOPATH=/go","PATH=` + imagePath + `"]`
	pip := []projectdeps.Mount{{Ecosystem: projectdeps.EcosystemPip, HostPath: "/host/pip-abc"}}
	goTree := []projectdeps.Mount{{Ecosystem: projectdeps.EcosystemGo, HostPath: "/host/go-abc"}}
	cases := []struct {
		name         string
		mounts       []projectdeps.Mount
		rolePath     string
		absent       bool // the image is not local until it is pulled
		pullErr      error
		inspect      string
		want         string // "" = no PATH in the argv
		wantInspects int
	}{
		{name: "image path", mounts: pip, inspect: inspected, want: scripts + imagePath, wantInspects: 1},
		{name: "after a podman warning", mounts: pip, inspect: "level=warning msg=\"x\"\n" + inspected, want: scripts + imagePath, wantInspects: 1},
		{name: "role path wins", mounts: pip, rolePath: "/role/bin", inspect: inspected, want: scripts + "/role/bin"},
		{name: "absent image is pulled", mounts: pip, absent: true, inspect: inspected, want: scripts + imagePath, wantInspects: 2},
		{name: "failed pull", mounts: pip, absent: true, pullErr: errors.New("registry unreachable"), wantInspects: 1},
		{name: "unreadable answer", mounts: pip, inspect: "not json", wantInspects: 1},
		{name: "image without a path", mounts: pip, inspect: `["A=b"]`, wantInspects: 1},
		{name: "go only", mounts: goTree, inspect: inspected},
		{name: "no mounts", inspect: inspected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inspects, local := 0, !tc.absent
			m := &Manager{
				logger: zerolog.Nop(),
				execPodman: func(_ context.Context, args []string) ([]byte, error) {
					if strings.Join(args[:2], " ") != "image inspect" {
						t.Errorf("unexpected podman call %v", args)
					}
					inspects++
					if !local {
						return []byte("Error: " + testAgentImage + ": image not known"), errors.New("exit status 125")
					}
					return []byte(tc.inspect + "\n"), nil
				},
				imagePullFunc: func(context.Context, string) error {
					local = tc.pullErr == nil
					return tc.pullErr
				},
			}
			cfg := &ContainerConfig{
				Image: testAgentImage, ProjectID: "p", Role: "coder", TaskID: "t",
				InputDir: t.TempDir(), OutputDir: t.TempDir(), WorkspaceDir: t.TempDir(),
				EnvVars: map[string]string{"FOO": "bar"}, DependencyMounts: tc.mounts,
			}
			if tc.rolePath != "" {
				cfg.EnvVars["PATH"] = tc.rolePath
			}
			args, err := m.RunArgsForTest(context.Background(), cfg, "host")
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, a := range args {
				if path, ok := strings.CutPrefix(a, "PATH="); ok {
					got = path
				}
			}
			if got != tc.want || inspects != tc.wantInspects {
				t.Errorf("PATH = %q after %d inspects, want %q after %d", got, inspects, tc.want, tc.wantInspects)
			}
			if cfg.EnvVars["PATH"] != tc.rolePath {
				t.Errorf("the caller's env was changed: PATH = %q", cfg.EnvVars["PATH"])
			}
		})
	}
}
