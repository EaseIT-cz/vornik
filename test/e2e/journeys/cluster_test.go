//go:build e2e_journeys

package journeys

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// Two daemons on one PostgreSQL, each with its own disk, as on two machines
// (GitHub #1539). One of them dies, hangs or loses the database while it works.
// The stand-ins say what ran how often.

const (
	lease    = 30 * time.Second // quickLease
	takeover = 4 * time.Minute  // lease, 90 s of grace, one scan each 30 s, and room for a loaded host
)

// shed is work that says when it starts and ends, and waits in between.
type shed struct{ started, done, goOn string }

func newShed(t *testing.T) shed {
	dir := t.TempDir()
	return shed{filepath.Join(dir, "started"), filepath.Join(dir, "done"), filepath.Join(dir, "go")}
}

func (s shed) script() []testbed.Script {
	return []testbed.Script{{Marker: paint, Steps: []testbed.Step{{ToolSuffix: "run_shell", Args: map[string]any{"command": fmt.Sprintf(
		"echo x >> %s; for i in $(seq 4000); do [ -e %s ] && break; sleep 0.1; done; echo x >> %s", s.started, s.goOn, s.done)}}},
		Final: testbed.Answer("The fence is blue.")}}
}

func (s shed) open(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(s.goOn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s shed) waitStarted(t *testing.T, n int, limit time.Duration) {
	t.Helper()
	testbed.Until(t, fmt.Sprintf("the work to start %d times", n), limit, func() string {
		if got := lines(t, s.started); got < n {
			return fmt.Sprint(got)
		}
		return ""
	})
}

func (s shed) ran(t *testing.T, started, done int) {
	t.Helper()
	if a, b := lines(t, s.started), lines(t, s.done); a != started || b != done {
		t.Errorf("the work started %d times and ended %d times, want %d and %d", a, b, started, done)
	}
}

// node starts one daemon of the cluster.
func node(t *testing.T, config func(string) string, scripts []testbed.Script, env ...string) *testbed.World {
	t.Helper()
	return testbed.Start(t, testbed.Options{Enterprise: true, Scripts: scripts, Env: env,
		Config: func(c string) string { return config(quickLease(c)) }})
}

// pairOf starts a cluster of two nodes.
func pairOf(t *testing.T, config func(string) string, scripts []testbed.Script) (a, b *testbed.World) {
	t.Helper()
	a = node(t, config, scripts)
	return a, node(t, config, scripts)
}

// workOn gives the cluster the shed's work while b looks away, so a takes it.
func workOn(t *testing.T, a, b *testbed.World, s shed) string {
	t.Helper()
	b.Freeze()
	defer b.Thaw()
	id := a.CreateTask(t, testbed.Shop, paint+".", "")
	s.waitStarted(t, 1, patience)
	return id
}

func runs(t *testing.T, w *testbed.World, id string) (all []execution) {
	t.Helper()
	var list struct{ Executions []execution }
	call(t, w, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/executions?pageSize=100", nil, &list)
	for _, x := range list.Executions {
		if x.TaskID == id {
			all = append(all, x)
		}
	}
	return all
}

// A node that joins, or comes back from an upgrade, leaves the work of a node
// that lives alone.
func TestClusterNodeJoinsWhileTheOtherWorks(t *testing.T) {
	t.Parallel()
	db, s := testbed.Postgres(t), newShed(t)
	a := node(t, db.Config, s.script())
	id := a.CreateTask(t, testbed.Shop, paint+".", "")
	s.waitStarted(t, 1, patience)
	b := node(t, db.Config, s.script())
	time.Sleep(lease + 60*time.Second) // past every lease and the joiner's own look at the other node
	s.open(t)
	if status, body := waitEnd(t, b, id); status != "COMPLETED" {
		t.Errorf("the task ended %s: %s", status, body)
	}
	s.ran(t, 1, 1)
	if all := runs(t, b, id); len(all) != 1 || all[0].Status != "COMPLETED" {
		t.Errorf("runs: %+v, want one that completed", all)
	}
}

// A node hangs for longer than its lease. The other one takes the task over;
// the first wakes up and gives its run up without a word in the database.
func TestClusterNodeHangsAndWakesUp(t *testing.T) {
	t.Parallel()
	db, s := testbed.Postgres(t), newShed(t)
	a, b := pairOf(t, db.Config, s.script())
	id := workOn(t, a, b, s)
	a.Freeze()
	begin := time.Now()
	s.waitStarted(t, 2, takeover)
	t.Logf("the other node took the task over %s after the first hung", time.Since(begin).Round(time.Second))
	a.Thaw()
	time.Sleep(lease) // the first one renews, and learns that its lease is gone
	if status, body := taskStatus(t, b, id); status != "RUNNING" {
		t.Errorf("after the first node woke up the task is %s: %s", status, body)
	}
	s.open(t)
	if status, body := waitEnd(t, b, id); status != "COMPLETED" {
		t.Errorf("the task ended %s: %s", status, body)
	}
	time.Sleep(5 * time.Second) // a late write of the first node would show
	if status, body := taskStatus(t, b, id); status != "COMPLETED" {
		t.Errorf("later the task is %s: %s", status, body)
	}
	completed := 0
	for _, x := range runs(t, b, id) {
		if x.Status == "COMPLETED" {
			completed++
		}
	}
	if completed != 1 {
		t.Errorf("%d runs completed, want 1: %+v", completed, runs(t, b, id))
	}
}

// completes checks that a task ended well and that one of its runs did.
func completes(t *testing.T, w *testbed.World, id string) {
	t.Helper()
	if status, body := waitEnd(t, w, id); status != "COMPLETED" {
		t.Errorf("task %s ended %s: %s", id, status, body)
	}
	n := 0
	all := runs(t, w, id)
	for _, x := range all {
		if x.Status == "COMPLETED" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d runs of task %s completed, want 1: %+v", n, id, all)
	}
}

// The machine of the node that leads and works dies. The other one finishes
// its work and what waits, and answers the chat; nothing is answered twice.
func TestClusterLeaderIsKilledWithWork(t *testing.T) {
	t.Parallel()
	const ask, reply = "When do you open tomorrow?", "We open at nine."
	const again, second = "And on Sunday?", "On Sunday we are closed."
	const wait = "Count the brushes"
	db, tg, s := testbed.Postgres(t), testbed.NewTelegram(t), newShed(t)
	config := func(c string) string { return db.Config(withTelegram(c)) }
	scripts := append(s.script(), testbed.Script{Marker: again, Final: second}, testbed.Script{Marker: ask, Final: reply},
		testbed.Script{Marker: wait, Final: testbed.Answer("Twelve.")})
	a := node(t, config, scripts, tg.Env...)
	b := node(t, config, scripts, tg.Env...)
	tg.Say(person, ask)
	heard := func(what string, limit time.Duration) {
		t.Helper()
		testbed.Until(t, "the answer "+what, limit, func() string {
			if len(tg.Sent(what)) > 0 {
				return ""
			}
			return fmt.Sprint(tg.Sent(""))
		})
	}
	heard(reply, patience)
	id := workOn(t, a, b, s)
	b.Freeze()
	var queued []string
	for range 3 {
		queued = append(queued, a.CreateTask(t, testbed.Shop, wait+".", ""))
	}
	a.Kill()
	a.PodmanKillAll(t)
	b.Thaw()
	begin := time.Now()
	s.open(t)
	tg.Say(person, again)
	heard(second, 3*time.Minute)
	t.Logf("the chat was answered by the other node after %s", time.Since(begin).Round(time.Second))
	s.waitStarted(t, 2, takeover)
	t.Logf("the running task was taken over after %s", time.Since(begin).Round(time.Second))
	completes(t, b, id)
	for _, q := range queued {
		completes(t, b, q)
	}
	time.Sleep(10 * time.Second)
	for _, text := range []string{reply, second} {
		if n := len(tg.Sent(text)); n != 1 {
			t.Errorf("%q was sent %d times, want once", text, n)
		}
	}
}

// A node loses the database for longer than its lease. It gives its work up,
// the other one does it, and after that both work.
func TestClusterNodeLosesTheDatabase(t *testing.T) {
	t.Parallel()
	const after = "Count the brushes"
	db, s := testbed.Postgres(t), newShed(t)
	scripts := append(s.script(), testbed.Script{Marker: after, Final: testbed.Answer("Twelve.")})
	port := portOf.FindStringSubmatch(db.DSN)[1]
	wire := testbed.NewWire(t, port)
	a := node(t, func(c string) string {
		return strings.Replace(db.Config(c), "  port: "+port+"\n", "  port: "+wire.Port+"\n", 1)
	}, scripts)
	b := node(t, db.Config, scripts)
	id := workOn(t, a, b, s)
	if wire.Cut() == 0 {
		t.Fatal("the first node had no connection to cut")
	}
	begin := time.Now()
	s.waitStarted(t, 2, takeover)
	t.Logf("the other node took the task over %s after the cut", time.Since(begin).Round(time.Second))
	wire.Mend()
	time.Sleep(lease)
	if status, body := taskStatus(t, b, id); status != "RUNNING" {
		t.Errorf("after the first node came back the task is %s: %s", status, body)
	}
	s.open(t)
	completes(t, b, id)
	b.Freeze()
	defer b.Thaw()
	completes(t, a, a.CreateTask(t, testbed.Shop, after+".", ""))
}

// A node is stopped in an orderly way and does not come back.
func TestClusterNodeStopsForGood(t *testing.T) {
	t.Parallel()
	db, s := testbed.Postgres(t), newShed(t)
	a, b := pairOf(t, db.Config, s.script())
	id := workOn(t, a, b, s)
	a.Stop()
	a.PodmanKillAll(t)
	begin := time.Now()
	s.waitStarted(t, 2, 2*takeover)
	t.Logf("the other node went on with the task %s after the stop", time.Since(begin).Round(time.Second))
	s.open(t)
	completes(t, b, id)
}

// One change of the configuration reloads each node once.
func TestClusterOneReloadIsOne(t *testing.T) {
	t.Parallel()
	a, b := pairOf(t, testbed.Postgres(t).Config, nil)
	const reloaded = "config reloaded successfully"
	count := func(w *testbed.World) int { return strings.Count(w.LogTail(1<<20), reloaded) }
	time.Sleep(5 * time.Second) // what a start reloads
	beforeA, beforeB := count(a), count(b)
	call(t, a, http.MethodPost, "/api/v1/config/reload", nil, nil)
	time.Sleep(15 * time.Second)
	if n, m := count(a)-beforeA, count(b)-beforeB; n != 1 || m != 1 {
		t.Errorf("one reload became %d on the first node and %d on the other, want 1 and 1", n, m)
	}
}

// A person cancels on one node what the other one runs: its agent stops.
func TestClusterCancelReachesTheOtherNode(t *testing.T) {
	t.Parallel()
	db, s := testbed.Postgres(t), newShed(t)
	a, b := pairOf(t, db.Config, s.script())
	id := workOn(t, a, b, s)
	call(t, b, http.MethodPost, "/api/v1/projects/"+testbed.Shop+"/tasks/"+id+"/cancel", nil, nil)
	time.Sleep(20 * time.Second)
	s.open(t)
	time.Sleep(3 * time.Second)
	s.ran(t, 1, 0)
	if status, body := taskStatus(t, b, id); status != "CANCELLED" {
		t.Errorf("the task is %s: %s", status, body)
	}
}

// GitHub #1568, found on a trial cluster on 2026-12-27: no node said which
// version it runs, so nobody saw a cluster of two versions.
func TestClusterNodesTellTheirVersion(t *testing.T) {
	t.Parallel()
	a, _ := pairOf(t, testbed.Postgres(t).Config, nil)
	var fleet struct {
		Nodes []struct{ InstanceID, Version string }
	}
	call(t, a, http.MethodGet, "/api/v1/cluster", nil, &fleet)
	if len(fleet.Nodes) != 2 {
		t.Fatalf("nodes: %+v, want 2", fleet.Nodes)
	}
	for _, n := range fleet.Nodes {
		if n.Version == "" {
			t.Errorf("a node without a version: %+v", fleet.Nodes)
		}
	}
}
