package executor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/registry"
)

// The daemon only MOUNTS project dependency trees; `vornikctl deps install`
// installs them (project dependency provisioning design §8.2, 2026-09-25).
// Until now nothing wired the mount at all: a project's dependencies: block
// passed validation and gave its agents nothing.

const mountsLock = "pkg==1.0 \\\n    --hash=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"

func depsPlan(t *testing.T, e *Executor) (*persistence.Task, *executionPlan, string) {
	t.Helper()
	ws := t.TempDir()
	e.config.ProjectWorkspacePath = ws
	e.config.DependencyCacheDir = filepath.Join(t.TempDir(), "deps")
	if err := os.MkdirAll(filepath.Join(ws, "p1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "p1", "requirements.lock"), []byte(mountsLock), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := &executionPlan{project: &registry.Project{ID: "p1", Dependencies: []projectdeps.Entry{{Ecosystem: projectdeps.EcosystemPip, Lockfile: "requirements.lock"}}}}
	return &persistence.Task{ID: "t1", ProjectID: "p1"}, plan, filepath.Join(ws, "p1")
}

func installFor(t *testing.T, e *Executor, root string, entries []projectdeps.Entry, images ...string) string {
	t.Helper()
	store := projectdeps.NewStore(e.config.DependencyCacheDir)
	key := projectdeps.NewResolver(store, "").Plan(root, entries)[0].Key
	body, err := projectdeps.EncodeMarker(projectdeps.MarkerMeta{Key: key, Images: images})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store.Path(key), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Path(key), projectdeps.CompletionMarker), body, 0o644); err != nil {
		t.Fatal(err)
	}
	return store.Path(key)
}

func TestDependencyMounts(t *testing.T) {
	e, rt, _, _, _ := setup()
	task, plan, root := depsPlan(t, e)

	if m, err := e.dependencyMounts(context.Background(), task, &executionPlan{project: &registry.Project{ID: "p1"}}, "img:1"); m != nil || err != nil {
		t.Fatalf("no manifest: no mounts and no error, got %v %v", m, err)
	}
	if _, err := e.dependencyMounts(context.Background(), task, plan, "img:1"); !errors.Is(err, projectdeps.ErrNotInstalled) || !strings.Contains(err.Error(), "vornikctl deps install p1") {
		t.Fatalf("not installed: want the install remedy, got %v", err)
	}
	path := installFor(t, e, root, plan.project.Dependencies, "img:1")
	if _, err := e.dependencyMounts(context.Background(), task, plan, "img:2"); !errors.Is(err, projectdeps.ErrInstalledForOtherImage) {
		t.Fatalf("installed for another image: want a refusal, got %v", err)
	}
	mounts, err := e.dependencyMounts(context.Background(), task, plan, "img:1")
	if err != nil || len(mounts) != 1 || mounts[0].HostPath != path {
		t.Fatalf("installed for this image: want its mount, got %+v %v", mounts, err)
	}

	// The mounts reach the container config.
	role := &registry.SwarmRole{Name: "coder", Runtime: registry.SwarmRoleRuntime{Image: "img:1"}}
	if _, err := e.startContainer(context.Background(), task, "e1", "img:1", "coder", "/tmp/in", "/tmp/out", "/tmp/work", role, "", e.config.DefaultTimeout, nil, mounts); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	got := rt.lastConfig.DependencyMounts
	rt.mu.Unlock()
	if len(got) != 1 || got[0].HostPath != path {
		t.Fatalf("container config mounts = %+v", got)
	}

	e.config.DependencyCacheDir = ""
	if _, err := e.dependencyMounts(context.Background(), task, plan, "img:1"); err == nil || !strings.Contains(err.Error(), "dependency_cache_path") {
		t.Fatalf("no cache configured: want a named refusal, got %v", err)
	}
}

func TestPlanDeclaresDependencies(t *testing.T) {
	if planDeclaresDependencies(nil) || planDeclaresDependencies(&executionPlan{}) || planDeclaresDependencies(&executionPlan{project: &registry.Project{}}) {
		t.Fatal("no manifest declares nothing")
	}
	if !planDeclaresDependencies(&executionPlan{project: &registry.Project{Dependencies: []projectdeps.Entry{{Ecosystem: projectdeps.EcosystemPip}}}}) {
		t.Fatal("a manifest declares dependencies")
	}
}

// The EaseIT-cz migration (2026-10-02-easeit-org-migration-design.md §5.2):
// a dependency tree installed before the move records the legacy image name,
// while the registry now hands the executor the canonical one. The tree still
// mounts; without canonicalising the marker it was refused as installed for
// another image, and the task lost its dependencies.
func TestDependencyMounts_TreeInstalledForLegacyNameMounts(t *testing.T) {
	e, _, _, _, _ := setup()
	task, plan, root := depsPlan(t, e)
	path := installFor(t, e, root, plan.project.Dependencies, "ghcr.io/grinco/vornik-agent:latest")
	mounts, err := e.dependencyMounts(context.Background(), task, plan, "ghcr.io/easeit-cz/vornik-agent:latest")
	if err != nil || len(mounts) != 1 || mounts[0].HostPath != path {
		t.Fatalf("a legacy-named tree must mount for the canonical image: %+v %v", mounts, err)
	}
}

// GitHub #81: a Go project's modules mount like a pip tree, and a worktree
// whose go.mod differs from the installed one refuses: a mission that adds a
// module stops there until the operator installs it (design §8.7.3).
func TestDependencyMounts_Go(t *testing.T) {
	e, _, _, _, _ := setup()
	task, plan, root := depsPlan(t, e)
	plan.project.Dependencies = []projectdeps.Entry{{Ecosystem: projectdeps.EcosystemGo, Lockfile: "go.sum"}}
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(root, "go.mod", "module m\n")
	write(root, "go.sum", "x v1.0.0 h1:abc=\n")
	path := installFor(t, e, root, plan.project.Dependencies, "img:1")

	plan.worktreeDir = t.TempDir()
	write(plan.worktreeDir, "go.mod", "module m\n")
	write(plan.worktreeDir, "go.sum", "x v1.0.0 h1:abc=\n")
	mounts, err := e.dependencyMounts(context.Background(), task, plan, "img:1")
	if err != nil || len(mounts) != 1 || mounts[0].HostPath != path || mounts[0].ContainerPath() != "/app/deps/go" {
		t.Fatalf("an unchanged worktree: want the installed tree, got %+v %v", mounts, err)
	}
	write(plan.worktreeDir, "go.mod", "module m\n\nrequire y v1.0.0\n")
	if _, err := e.dependencyMounts(context.Background(), task, plan, "img:1"); !errors.Is(err, projectdeps.ErrNotInstalled) || !strings.Contains(err.Error(), "vornikctl deps install p1") {
		t.Fatalf("a changed go.mod: want the install remedy, got %v", err)
	}
}

// Design §8.13: a step on a rebuilt image says so, from the id the step's
// record already carries. A Go tree fits any build, and an id nobody could read
// proves nothing.
func TestWarnImageRebuiltSinceInstall(t *testing.T) {
	const oldID, newID = "sha256:aaa", "sha256:bbb"
	for _, tt := range []struct {
		name, installed, running string
		warn                     bool
	}{
		{"rebuilt", oldID, newID, true},
		{"same", oldID, oldID, false},
		{"same, podman's bare form", "aaa", oldID, false},
		{"no id in the marker, or a Go tree", "", newID, false},
		{"running id unknown", oldID, "", false},
	} {
		var log bytes.Buffer
		e := &Executor{logger: zerolog.New(&log)}
		e.warnImageRebuiltSinceInstall(&persistence.Task{ID: "t1", ProjectID: "p1"}, "img:1", tt.running, []projectdeps.Mount{{ImageID: tt.installed}})
		if got := strings.Contains(log.String(), "deps install p1 --reinstall"); got != tt.warn {
			t.Errorf("%s: warned=%v, want %v: %s", tt.name, got, tt.warn, log.String())
		}
	}
}
