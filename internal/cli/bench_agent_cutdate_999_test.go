package cli

import (
	"bytes"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #999 (public agent benchmark design §6): the report says when the
// task set was published and whether the run began before that.
func TestTaskSetCutLine999(t *testing.T) {
	cases := []struct {
		name string
		m    agentbench.RunManifest
		want string
	}{
		{"published, run after", agentbench.RunManifest{TaskSetCutDate: "2026-12-01", StartedOn: "2026-12-03"},
			"task set cut\t2026-12-01"},
		{"published, run before", agentbench.RunManifest{TaskSetCutDate: "2026-12-03", StartedOn: "2026-11-30"},
			"task set cut\t2026-12-03 (the run began before it)"},
		{"published, start unknown", agentbench.RunManifest{TaskSetCutDate: "2026-12-03"},
			"task set cut\t2026-12-03"},
		{"not published", agentbench.RunManifest{StartedOn: "2026-12-03"},
			"task set\tnot a published set (no cut date)"},
		// Review F3: a journal written before #999 carries neither date; it is
		// not called unpublished.
		{"old journal, published set", agentbench.RunManifest{Arm: agentbench.ArmFields{TaskSetSHA256: publishedDigest999(t)}},
			"task set cut\t2026-08-14 (looked up: the journal predates cut-date recording)"},
		{"old journal, unknown set", agentbench.RunManifest{Arm: agentbench.ArmFields{TaskSetSHA256: "deadbeef"}},
			"task set cut\tnot recorded (the journal predates cut-date recording)"},
	}
	for _, c := range cases {
		if got := taskSetCutLine(c.m); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// publishedDigest999 is dev-swarm-tasks-v1's digest (cut 2026-08-14).
func publishedDigest999(t *testing.T) string {
	t.Helper()
	tasks, err := loadTaskSet("../agentbench/tasksets/dev-swarm-tasks-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := agentbench.DigestTasks(tasks)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Review 133b F2: taskset-hash prints the date after the digest and count, so
// the first field the reproduce script reads is still the digest.
func TestTaskSetHashPrintsCutDate999(t *testing.T) {
	var out bytes.Buffer
	cmd := benchAgentTaskSetHashCmd
	cmd.SetOut(&out)
	if err := runBenchAgentTaskSetHash(cmd, []string{"../agentbench/tasksets/dev-swarm-tasks-v1.json"}); err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(out.String())
	if len(f) < 5 || f[0] != publishedDigest999(t) || f[len(f)-1] != "2026-08-14" || f[len(f)-2] != "cut" {
		t.Fatalf("got %q", out.String())
	}
}
