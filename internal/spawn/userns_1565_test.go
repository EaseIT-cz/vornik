package spawn

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// GitHub #1565 (found 2026-12-27 on the first real start of the shipped
// cluster): a worker in a container runs Podman as root. Podman's own keep-id
// maps one range over the container's two id ranges there and the kernel
// refuses it, so every agent failed. The gate gives the same mapping in
// explicit parts. #1218's keep-id:uid=N,gid=M passed the config check and was
// refused here, at every start.
const testAgentImage1565 = "ghcr.io/easeit-cz/vornik-agent:latest"

func args1565(t *testing.T, euid int, argv ...string) []string {
	t.Helper()
	old := effectiveUID
	effectiveUID = func() int { return euid }
	t.Cleanup(func() { effectiveUID = old })
	cmd, err := PodmanAgent(context.Background(), "", append(append([]string{"run"}, argv...), testAgentImage1565))
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	return cmd.Args()[1:]
}

func TestUserns1565_KeepIDWithUIDPassesTheGate(t *testing.T) {
	got := args1565(t, 1001, "--userns", "keep-id:uid=1000,gid=1000", "--user", "1000:1000")
	if !slices.Contains(got, "keep-id:uid=1000,gid=1000") {
		t.Fatalf("a rootless daemon keeps podman's own keep-id: %v", got)
	}
}

func TestUserns1565_ARootDaemonMapsInParts(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		user string
	}{
		{[]string{"--userns", "keep-id:uid=1234,gid=1234", "--user", "1234:1234"}, "1234:1234"},
		{[]string{"--userns=keep-id", "--user", "1000:1000"}, "1000:1000"},
		// The sandbox runner names no user for a root daemon.
		{[]string{"--userns=keep-id"}, "1000:1000"},
	} {
		got := args1565(t, 0, tc.argv...)
		line := strings.Join(got, " ")
		id, _, _ := strings.Cut(tc.user, ":")
		for _, want := range []string{"--uidmap " + id + ":0:1", "--uidmap 0:1:" + id, "--gidmap " + id + ":0:1", "--gidmap 0:1:" + id, "--user " + tc.user} {
			if strings.Count(line, want) != 1 {
				t.Errorf("%v: want %q once in %s", tc.argv, want, line)
			}
		}
		if strings.Contains(line, "--userns") {
			t.Errorf("%v: podman refuses --userns beside a map: %s", tc.argv, line)
		}
		if got[len(got)-1] != testAgentImage1565 {
			t.Errorf("the image is no longer last: %s", line)
		}
	}
}

// A caller cannot pass its own map, and other modes are left as they are.
func TestUserns1565_TheGateStaysClosed(t *testing.T) {
	for _, argv := range [][]string{
		{"--uidmap", "0:0:1"}, {"--gidmap", "0:0:1"}, {"--userns", "keep-id:size=9"},
		{"--userns", "container:x"}, {"--userns", "ns:/proc/1/ns/user"},
	} {
		if _, err := PodmanAgent(context.Background(), "", append(append([]string{"run"}, argv...), testAgentImage1565)); err == nil {
			t.Errorf("%v passed the gate", argv)
		}
	}
	if got := args1565(t, 0, "--userns", "private"); !slices.Contains(got, "private") {
		t.Errorf("private was changed: %v", got)
	}
}
