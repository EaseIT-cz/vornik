package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/projectdeps"
)

// GitHub #1365, production, 2026-12-25: every changed lock file stopped an
// unattended mission until a person ran the install for that project.

// allFixture is three projects over one cache; the middle one cannot install.
func allFixture(t *testing.T) []depsInstallInput {
	t.Helper()
	first, broken, last := depsFixture(t), depsFixture(t), depsFixture(t)
	first.ProjectID, broken.ProjectID, last.ProjectID = "first", "broken", "last"
	broken.CacheDir, last.CacheDir = first.CacheDir, first.CacheDir
	for in, body := range map[*depsInstallInput]string{&broken: "pkg==1.0\n", &last: strings.Replace(depsLock, "==", "==9.", 1)} {
		if err := os.WriteFile(filepath.Join(in.ProjectRoot, "requirements.lock"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return []depsInstallInput{first, broken, last}
}

func installed(in depsInstallInput) bool {
	return projectdeps.NewResolver(projectdeps.NewStore(in.CacheDir), "").Plan(in.ProjectRoot, in.Entries)[0].Materialised
}

func TestDepsInstallAll1365_OneFailureDoesNotStopTheOthers(t *testing.T) {
	ins := allFixture(t)
	ins = append(ins, depsInstallInput{ProjectID: "unreadable", Problem: errors.New("no such swarm")})
	var out bytes.Buffer
	err := runDepsInstallAll(context.Background(), ins, goodRunner().run, &out)
	if err == nil {
		t.Fatal("a failed project must end the command with an error")
	}
	for _, want := range []string{"project broken: ", "--hash", "project unreadable: no such swarm"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}
	if !installed(ins[0]) || !installed(ins[2]) {
		t.Fatalf("the projects around the broken one must be installed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "projects that declare dependencies: 4; nothing missing in 0, installed for 2, failed 2") {
		t.Errorf("the summary must count what was examined:\n%s", out.String())
	}
}

func TestDepsInstallAll1365_NothingMissingIsCheapAndQuiet(t *testing.T) {
	ins := allFixture(t)
	ins = []depsInstallInput{ins[0], ins[2]}
	if err := runDepsInstallAll(context.Background(), ins, goodRunner().run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	f := goodRunner()
	var out bytes.Buffer
	if err := runDepsInstallAll(context.Background(), ins, f.run, &out); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Errorf("nothing is missing, so podman must not be started: %v", f.calls)
	}
	if got := out.String(); got != "projects that declare dependencies: 2; nothing missing in 2, installed for 0, failed 0\n" {
		t.Errorf("want one line, got:\n%s", got)
	}
}

// The unattended run replaces nothing: a tree for other images is reported.
func TestDepsInstallAll1365_TreeForOtherImagesIsAnError(t *testing.T) {
	in := depsFixture(t)
	if err := runDepsInstall(context.Background(), in, goodRunner().run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	in.RoleImages = map[string][]string{"other:1": {"coder"}}
	f := goodRunner()
	f.ids["other:1"] = "sha256:bbb"
	if err := runDepsInstallAll(context.Background(), []depsInstallInput{in}, f.run, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "--reinstall") {
		t.Fatalf("want the refusal that names --reinstall, got %v", err)
	}
}

func TestDepsInstall1365_Arguments(t *testing.T) {
	defer func() { depsAll, depsReinstall = false, false }()
	for _, tc := range []struct {
		args           []string
		all, reinstall bool
		ok             bool
	}{
		{args: []string{"p"}, ok: true},
		{args: []string{"p"}, reinstall: true, ok: true},
		{all: true, ok: true},
		{},
		{args: []string{"p", "q"}},
		{args: []string{"p"}, all: true},
		{all: true, reinstall: true},
	} {
		depsAll, depsReinstall = tc.all, tc.reinstall
		if err := depsInstallCmd.Args(depsInstallCmd, tc.args); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
