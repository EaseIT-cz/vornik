package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/projectdeps"
)

// GitHub #1367: installed trees piled up, 719 MB for each change of go.sum.

// lockVersion writes the project's lock file as version v.
func lockVersion(t *testing.T, dir, v string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "requirements.lock"), []byte(strings.Replace(depsLock, "==", "=="+v+".", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// installedOld installs the project's current tree, unused for a month.
func installedOld(t *testing.T, in depsInstallInput) string {
	t.Helper()
	if err := runDepsInstall(context.Background(), in, goodRunner().run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	store := projectdeps.NewStore(in.CacheDir)
	key := projectdeps.NewResolver(store, "").Plan(in.ProjectRoot, in.Entries)[0].Key
	meta, err := store.ReadMarker(key)
	if err != nil {
		t.Fatal(err)
	}
	month := time.Now().AddDate(0, -1, 0)
	meta.Completed = month
	body, err := projectdeps.EncodeMarker(meta)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(store.Path(key), projectdeps.CompletionMarker)
	if err := os.WriteFile(marker, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(marker, month, month); err != nil {
		t.Fatal(err)
	}
	return store.Path(key)
}

func isDir(path string) bool { info, err := os.Stat(path); return err == nil && info.IsDir() }

func TestDepsPrune1367_PreviewThenApply(t *testing.T) {
	in := depsFixture(t)
	lockVersion(t, in.ProjectRoot, "1")
	gone := installedOld(t, in)
	lockVersion(t, in.ProjectRoot, "2")
	ofTask := installedOld(t, in)
	lockVersion(t, filepath.Join(in.ProjectRoot, ".worktrees", "task-1"), "2")
	if err := os.MkdirAll(filepath.Join(in.ProjectRoot, ".worktrees", "older-than-the-lock-file"), 0o755); err != nil {
		t.Fatal(err)
	}
	lockVersion(t, in.ProjectRoot, "3")
	current := installedOld(t, in)

	run := func(apply bool) string {
		t.Helper()
		var out bytes.Buffer
		if err := runDepsPrune(context.Background(), depsCache{Dir: in.CacheDir}, []depsInstallInput{in}, defaultPruneGrace, apply, goodRunner().run, &out); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		return out.String()
	}
	if out := run(false); !isDir(gone) || !strings.Contains(out, "would remove  "+gone) || !strings.Contains(out, "would remove 1 tree(s)") || !strings.Contains(out, "kept 2 that lock files name") || !strings.Contains(out, "--apply") {
		t.Fatalf("the preview:\n%s", out)
	}
	if out := run(true); isDir(gone) || !strings.Contains(out, "removed  "+gone) {
		t.Fatalf("the removal:\n%s", out)
	}
	if !isDir(ofTask) || !isDir(current) {
		t.Fatal("a tree that the checkout or a waiting task names was removed")
	}
	if out := run(true); !strings.Contains(out, "removed 0 tree(s)") {
		t.Fatalf("nothing is left to remove:\n%s", out)
	}
}

// "Not examined" must not read like "nothing to remove".
func TestDepsPrune1367_AnythingUnreadableKeepsEveryTree(t *testing.T) {
	in := depsFixture(t)
	tree := installedOld(t, in)
	for name, tc := range map[string]struct {
		cache depsCache
		other func(*depsInstallInput)
		want  string
	}{
		"a project without its swarm":     {other: func(o *depsInstallInput) { o.Problem = errors.New("no such swarm") }, want: "project other: no such swarm"},
		"a lock file that is not there":   {other: func(o *depsInstallInput) { o.Entries[0].Lockfile = "gone.lock" }, want: "gone.lock"},
		"a branch of origin not there":    {other: func(o *depsInstallInput) { o.Upstream = projectdeps.Upstream{Tracked: true, Branch: "main"} }, want: "origin/main"},
		"a task's lock file without hash": {other: func(o *depsInstallInput) { writeUnpinned(t, filepath.Join(o.ProjectRoot, ".worktrees", "t1")) }, want: "--hash"},
		"a project file that is refused":  {cache: depsCache{Unread: []error{errors.New("projects/x.yaml is refused")}}, other: func(*depsInstallInput) {}, want: "projects/x.yaml"},
	} {
		other := depsFixture(t)
		other.ProjectID, other.CacheDir, tc.cache.Dir = "other", in.CacheDir, in.CacheDir
		lockVersion(t, other.ProjectRoot, "7")
		tc.other(&other)
		var out bytes.Buffer
		err := runDepsPrune(context.Background(), tc.cache, []depsInstallInput{other}, defaultPruneGrace, true, goodRunner().run, &out)
		if err == nil || !strings.Contains(err.Error(), "no tree was examined") || !strings.Contains(err.Error(), tc.want) || !isDir(tree) {
			t.Errorf("%s: %v\n%s", name, err, out.String())
		}
	}
}

// A refused grace time looked like an empty cache: "removed 0 tree(s)".
func TestDepsPrune1367_ARefusalPrintsNoSummary(t *testing.T) {
	in := depsFixture(t)
	tree := installedOld(t, in)
	var out bytes.Buffer
	err := runDepsPrune(context.Background(), depsCache{Dir: in.CacheDir}, nil, time.Minute, true, goodRunner().run, &out)
	if err == nil || !strings.Contains(err.Error(), "no tree was examined") || out.Len() != 0 || !isDir(tree) {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

func writeUnpinned(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "requirements.lock"), []byte("pkg==1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An install that finds its tree there keeps a prune from taking it (design
// §8.16.5), for one project and for all.
func TestDepsPrune1367_AnInstallRecordsTheUse(t *testing.T) {
	for name, install := range map[string]func(depsInstallInput) error{
		"one": func(in depsInstallInput) error {
			return runDepsInstall(context.Background(), in, goodRunner().run, &bytes.Buffer{})
		},
		"all": func(in depsInstallInput) error {
			return runDepsInstallAll(context.Background(), []depsInstallInput{in}, goodRunner().run, &bytes.Buffer{})
		},
	} {
		in := depsFixture(t)
		tree := installedOld(t, in)
		if err := install(in); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runDepsPrune(context.Background(), depsCache{Dir: in.CacheDir}, nil, defaultPruneGrace, true, goodRunner().run, &out); err != nil || !isDir(tree) || !strings.Contains(out.String(), "1 used in the last") {
			t.Errorf("%s: %v\n%s", name, err, out.String())
		}
	}
}

// The timer's run on a full disk: the install fails, the old tree goes all the
// same, and the command still ends with the failure.
func TestDepsPrune1367_PrunesAlsoAfterAFailedInstall(t *testing.T) {
	in := depsFixture(t)
	old := installedOld(t, in)
	lockVersion(t, in.ProjectRoot, "2")
	full := goodRunner()
	full.pipErr = errors.New("no space left on device")
	var out bytes.Buffer
	err := depsCache{Dir: in.CacheDir}.installAllAndPrune(context.Background(), []depsInstallInput{in}, full.run, &out)
	if err == nil || !strings.Contains(err.Error(), "no space left") || isDir(old) {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if err := (depsCache{Dir: in.CacheDir}).installAllAndPrune(context.Background(), []depsInstallInput{in}, goodRunner().run, &out); err != nil || !installed(in) {
		t.Fatalf("the next run: %v\n%s", err, out.String())
	}
}

func TestDepsPrune1367_OnlyAllMayPruneAfterAnInstall(t *testing.T) {
	defer func() { depsAll, depsPrune = false, false }()
	depsPrune = true
	if err := depsInstallCmd.Args(depsInstallCmd, []string{"p"}); err == nil {
		t.Error("--prune with one project must be refused")
	}
	depsAll = true
	if err := depsInstallCmd.Args(depsInstallCmd, nil); err != nil {
		t.Error(err)
	}
}

// The registry skips a project file it cannot read and goes on. A prune must
// hear of it: the project's trees would look like nobody's.
func TestDepsPrune1367_ARefusedProjectFileIsReported(t *testing.T) {
	dir := t.TempDir()
	configs := filepath.Join(dir, "configs")
	for _, sub := range []string{"projects", "swarms", "workflows"} {
		if err := os.MkdirAll(filepath.Join(configs, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(dir, "config.yaml")
	for path, body := range map[string]string{
		config: "api:\n  auth_enabled: false\ndatabase:\n  host: localhost\n  port: 5432\n  user: test\n  name: test\nruntime:\n  dependency_cache_path: " + filepath.Join(dir, "deps") +
			"\n  project_workspace_path: " + filepath.Join(dir, "ws") + "\n",
		filepath.Join(configs, "projects", "broken.yaml"): "projectId: broken\nno_such_key: 1\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("VORNIK_CONFIG", config)
	t.Setenv("VORNIK_CONFIGS_DIR", configs)
	_, cache, err := loadDepsInputs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := errors.Join(cache.Unread...); got == nil || !strings.Contains(got.Error(), "broken.yaml") || !strings.Contains(got.Error(), "holds no project") {
		t.Fatalf("want the refused file and the empty configuration, got %v", got)
	}
}
