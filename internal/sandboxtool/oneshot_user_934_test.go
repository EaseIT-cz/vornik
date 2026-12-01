package sandboxtool

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #934 (process-spawn law design, Amendment 2026-11-27): every sandbox
// one-shot ran --userns=keep-id with no --user, so it ran as the image's baked
// uid. With the published agent image (uid 1000) on the reference host (uid
// 1001), 7 of 8 sandbox probes failed with Permission denied on /in and /out.
// A one-shot now runs as the daemon's uid:gid, the owner of every host
// directory it mounts.
//
// Found at: production (the reference host's doctor after a pull, 2026-11-27)
// Regression test at: unit (these tests), plus a doctor run with the published image
// Lower because: the CI lanes run where the image's uid and the host's agree,
// so the mismatch cannot occur there.

func TestOneShotUser_934(t *testing.T) {
	if got := oneShotUser(true, 1001, 2002); got != "1001:2002" {
		t.Fatalf("rootless: want exactly \"1001:2002\" (uid, then the gid argument), got %q", got)
	}
	if got := oneShotUser(false, 0, 0); got != "" {
		t.Fatalf("rootful: want no --user, got %q", got)
	}
}

func TestFromConfig_SetsTheOneShotUser_934(t *testing.T) {
	defer func(f func() (int, int)) { processIDs = f }(processIDs)

	processIDs = func() (int, int) { return 1001, 1001 }
	cfg, err := FromConfig(config.SandboxToolsConfig{}, "img", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "1001:1001" {
		t.Fatalf("rootless: want the process's uid:gid, got %q", cfg.User)
	}

	processIDs = func() (int, int) { return 0, 0 }
	cfg, err = FromConfig(config.SandboxToolsConfig{}, "img", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "" {
		t.Fatalf("as root: want no --user, got %q", cfg.User)
	}
}

func TestArgv_PassesTheResolvedUser_934(t *testing.T) {
	r := newRunner(t, &fakePodman{}, func(c *Config) { c.User = "1001:1001" })
	argv := r.argv(Spec{Feature: FeatureRender, Entrypoint: "tool"}, "vornik-sbx-ab", "/a", "/b")
	j := strings.Join(argv, " ")
	ui, ii := strings.Index(j, "--user 1001:1001"), strings.Index(j, "localhost/vornik-agent:test")
	if ui < 0 || ii < 0 || ui > ii {
		t.Fatalf("want --user 1001:1001 before the image: %v", argv)
	}
	r = newRunner(t, &fakePodman{}, nil)
	for _, a := range r.argv(Spec{Feature: FeatureRender, Entrypoint: "tool"}, "n", "/a", "/b") {
		if a == "--user" { // --userns=keep-id is a different flag
			t.Fatal("without a User the argv carries no --user")
		}
	}
}

// The user and the mount owner are tied (review 5311 F2): the scratch the
// runner mounts as /out belongs to the process, and the one-shot runs as it.
func TestArgv_OneShotRunsAsTheMountOwner_934(t *testing.T) {
	scratch := t.TempDir()
	st, err := os.Stat(scratch)
	if err != nil {
		t.Fatal(err)
	}
	owner := ownerOf(t, st)
	cfg, err := FromConfig(config.SandboxToolsConfig{}, "localhost/vornik-agent:test", scratch)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		t.Skip("as root the one-shot takes podman's own mapping")
	}
	if !strings.HasPrefix(cfg.User, strconv.Itoa(owner)+":") {
		t.Fatalf("the one-shot runs as %q but /out's scratch belongs to uid %d", cfg.User, owner)
	}
}
