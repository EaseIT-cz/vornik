package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// pauseFailurePodman is a podman whose `run` fails with a broken pause process
// until `system migrate` was called.
type pauseFailurePodman struct {
	mu         sync.Mutex
	ps         string
	psErr      error
	migrateErr error
	calls      []string
}

func (p *pauseFailurePodman) exec(_ context.Context, args []string) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	call := strings.Join(args, " ")
	if args[0] == "run" {
		call = "run"
	}
	p.calls = append(p.calls, call)
	switch args[0] {
	case "run":
		if p.count("system migrate") == 0 || p.migrateErr != nil {
			return []byte("Error: invalid internal status, unable to create a new pause process: cannot set up namespace using \"/usr/bin/newuidmap\": exit status 1"), errors.New("exit status 125")
		}
		return []byte("cid-1370\n"), nil
	case "ps":
		return []byte(p.ps), p.psErr
	case "system":
		return nil, p.migrateErr
	}
	return []byte("[]"), nil
}

func (p *pauseFailurePodman) count(call string) int {
	n := 0
	for _, c := range p.calls {
		if c == call {
			n++
		}
	}
	return n
}

// GitHub #1370: `podman system migrate` stops every container of the user, not
// only this daemon's. The start repaired itself with it unasked. It runs only
// when podman lists no live container; otherwise the step's error and the log
// name the command, what it does and why it was not run.
func TestPauseRepair_RunsOnlyWithNoLiveContainer_1370(t *testing.T) {
	for _, tc := range []struct {
		name, ps   string
		psErr      error
		migrateErr error
		migrates   bool
		why        string // part of the error; empty: the start succeeds
	}{
		{name: "no container", ps: `[]`, migrates: true},
		{name: "only ended ones", ps: `[{"ID":"a","State":"exited"},{"ID":"b","State":"created"},{"ID":"c","State":"stopped"}]`, migrates: true},
		{name: "another program's runs", ps: `[{"ID":"a","State":"exited"},{"ID":"b","Names":["someones-db"],"State":"running"}]`, why: "1 live container"},
		{name: "another agent of this daemon runs", ps: `[{"ID":"b","State":"running","Labels":{"vornik.managed":"true"}}]`, why: "1 live container"},
		{name: "a paused one", ps: `[{"ID":"b","State":"paused"}]`, why: "1 live container"},
		{name: "a state this code does not know", ps: `[{"ID":"b","State":"thawing"},{"ID":"c"}]`, why: "2 live container"},
		{name: "the list fails", ps: "Error: cannot set up namespace", psErr: errors.New("exit status 125"), why: "could not be listed"},
		{name: "the list is not JSON", ps: "WARN[0000] something\n[]", why: "could not be listed"},
		{name: "the list is empty output", ps: "", why: "could not be listed"},
		{name: "the repair fails", ps: `[]`, migrateErr: errors.New("exit status 1"), migrates: true, why: "was run and failed"},
	} {
		for flow, mode := range map[string]string{"configured mode": "keep-id", "fallback chain": ""} {
			t.Run(tc.name+"/"+flow, func(t *testing.T) {
				p := &pauseFailurePodman{ps: tc.ps, psErr: tc.psErr, migrateErr: tc.migrateErr}
				var log strings.Builder
				m := &Manager{podmanPath: "/bin/false", logger: zerolog.New(&log), defaultTimeout: time.Minute, userNSMode: mode, execPodman: p.exec}
				id, err := m.StartContainer(context.Background(), &ContainerConfig{Image: "localhost/vornik-agent:test", ProjectID: "p", Role: "r", TaskID: "t"})
				if got := p.count("system migrate"); (got == 1) != tc.migrates || got > 1 {
					t.Fatalf("system migrate ran %d times, want it to run: %v (%v)", got, tc.migrates, p.calls)
				}
				if tc.migrates {
					before := p.count("ps --all --format json")
					if before == 0 {
						t.Error("the repair ran without looking at the user's containers")
					}
				}
				if tc.why == "" {
					if err != nil || id != "cid-1370" {
						t.Fatalf("start = %q, %v", id, err)
					}
					return
				}
				if err == nil {
					t.Fatal("the start succeeded")
				}
				for where, text := range map[string]string{"error": err.Error(), "log": log.String()} {
					for _, part := range []string{"podman system migrate", "every container of this user", tc.why} {
						if !strings.Contains(text, part) {
							t.Errorf("the %s lacks %q: %s", where, part, text)
						}
					}
					if strings.Contains(text, "someones-db") {
						t.Errorf("the %s names another program's container", where)
					}
				}
			})
		}
	}
}

// Another failure looks at nothing and repairs nothing.
func TestPauseRepair_LeavesOtherFailuresAlone_1370(t *testing.T) {
	rec := &callRecorder569{runErrs: []string{"Error: no space left on device"}}
	m := manager569(rec)
	if _, err := m.StartContainer(context.Background(), config569()); err == nil || strings.Contains(err.Error(), "migrate") {
		t.Fatalf("error = %v", err)
	}
	for _, c := range rec.verbs() {
		if strings.HasPrefix(c, "ps ") || strings.HasPrefix(c, "system ") {
			t.Errorf("podman %s was called", c)
		}
	}
}
