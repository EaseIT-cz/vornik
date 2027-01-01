//go:build e2e_journeys

package journeys

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// GitHub #1688, 2026-12-30: two upgrades restarted the service while three
// tasks ran. All six runs were recorded as failed: two of three tasks stayed
// PAUSED each time, the third spent an attempt. A restart may repeat the step it
// interrupts; it may not cost the task anything else.
//
// Later the same day, a real install: the stop ended the containers too, and
// each step was started once more in the service's last seconds.
func TestRestartedDuringAStep1688(t *testing.T) {
	t.Parallel()
	for name, containersToo := range map[string]bool{"the waits end": false, "the containers end": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			restartedDuringAStep(t, containersToo)
		})
	}
}

func restartedDuringAStep(t *testing.T, containersToo bool) {
	t.Helper()
	const mow = "Mow the lawn behind the shop"
	dir := t.TempDir()
	started, goOn := filepath.Join(dir, "started"), filepath.Join(dir, "go")
	w := testbed.Start(t, testbed.Options{Scripts: []testbed.Script{{Marker: mow, Steps: []testbed.Step{
		{ToolSuffix: "run_shell", Args: map[string]any{"command": fmt.Sprintf(
			"echo x >> %s; for i in $(seq 600); do [ -e %s ] && break; sleep 0.1; done", started, goOn)}}},
		Final: testbed.Answer("The lawn is short.")}}})
	var ids []string
	for i := 0; i < 3; i++ {
		ids = append(ids, w.CreateTask(t, testbed.Shop, fmt.Sprintf("%s, part %d.", mow, i+1), ""))
	}
	testbed.Until(t, "two tools to start", patience, func() string { // the project runs two at a time
		if n := lines(t, started); n < 2 {
			return fmt.Sprintf("%d started", n)
		}
		return ""
	})
	if n := w.StopService(containersToo); n == 0 {
		t.Fatal("no podman wait ran at the stop, so this test shows nothing")
	}
	if n := lines(t, started); n != 2 {
		t.Errorf("%d steps had started when the service had stopped, want the 2 it interrupted", n)
	}
	if err := os.WriteFile(goOn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.StartAgain(t)
	for _, id := range ids {
		if status, body := waitEnd(t, w, id); status != "COMPLETED" {
			t.Errorf("task %s ended %s: %s", id, status, body)
		}
		var attempt int
		if err := w.DB(t).QueryRow("SELECT attempt FROM tasks WHERE id = ?", id).Scan(&attempt); err != nil || attempt > 1 {
			t.Errorf("task %s is at attempt %d (%v), want the first", id, attempt, err)
		}
	}
}

// The updater on a busy installation (#1688): its wait holds the queued tasks,
// lets the running ones finish, and after the restart the queued ones run.
func TestAnUpdateWaitsForRunningWork1688(t *testing.T) {
	t.Parallel()
	const rake = "Rake the leaves behind the shop"
	started := filepath.Join(t.TempDir(), "started")
	r := testbed.ThisTree(t, testbed.HasEnterprise())
	w := testbed.StartRelease(t, r, testbed.Options{Enterprise: testbed.HasEnterprise(), Scripts: []testbed.Script{{Marker: rake, Steps: []testbed.Step{
		{ToolSuffix: "run_shell", Args: map[string]any{"command": "echo x >> " + started + "; sleep 6"}}},
		Final: testbed.Answer("The leaves are in the bin.")}}})
	var ids []string
	for i := 0; i < 4; i++ { // the project runs two at a time
		ids = append(ids, w.CreateTask(t, testbed.Shop, fmt.Sprintf("%s, part %d.", rake, i+1), ""))
	}
	testbed.Until(t, "a tool to start", patience, func() string {
		if lines(t, started) > 0 {
			return ""
		}
		return "nothing"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := w.CtlCommand(ctx)
	cmd.Path, cmd.Args = "/bin/bash", []string{"bash", filepath.Join(r.Tree, "scripts", "deploy-idle-gate.sh"),
		"--drain", "--rounds", "60", "--task-rounds", "60", "--interval", "1", "--drain-ttl", "60"}
	cmd.Env = append(cmd.Env, "PATH="+filepath.Dir(w.CtlCommand(ctx).Path)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the wait failed: %v\n%s", err, out)
	}
	count := func(status string) (n int) {
		if err := w.DB(t).QueryRow("SELECT count(*) FROM tasks WHERE status = ?", status).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if done, queued := count("COMPLETED"), count("QUEUED"); done < 1 || queued < 1 || done+queued != len(ids) {
		t.Fatalf("after the wait %d tasks are finished and %d queued, want some of each and none running", done, queued)
	}
	w.Stop()
	w.StartAgain(t)
	for _, id := range ids {
		if status, body := waitEnd(t, w, id); status != "COMPLETED" {
			t.Errorf("task %s ended %s: %s", id, status, body)
		}
	}
	if n := lines(t, started); n != len(ids) {
		t.Errorf("%d steps ran for %d tasks: the update repeated work", n, len(ids))
	}
}
