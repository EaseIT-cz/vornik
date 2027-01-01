//go:build e2e_journeys

// Package journeys holds the end-to-end journeys of GitHub #1381: what
// happens to an installation over its life, on a real daemon with stand-ins
// (testing design 19, section 19). They never gate a release: their workflow
// starts when a surface they cover changes, or by hand. Run them with
// make test-e2e-upgrade and make test-e2e-killed.
package journeys

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/testenv"
	"vornik.io/vornik/test/e2e/hermes"
	"vornik.io/vornik/test/e2e/testbed"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m, testbed.Main)) }

// call is a request as the administrator that has to succeed.
func call(t *testing.T, w *testbed.World, method, path string, in, out any) string {
	t.Helper()
	status, body := w.Call(t, method, path, in, out)
	if status >= 300 {
		t.Fatalf("%s %s: HTTP %d: %s", method, path, status, body)
	}
	return body
}

// ctl is a vornikctl command that has to succeed.
func ctl(t *testing.T, w *testbed.World, args ...string) string {
	t.Helper()
	out, err := w.Ctl(args...)
	if err != nil {
		t.Fatalf("vornikctl %v: %v\n%s", args, err, out)
	}
	return out
}

// taskStatus asks the API, so it works on both databases.
func taskStatus(t *testing.T, w *testbed.World, id string) (status, body string) {
	t.Helper()
	var task struct {
		Status string `json:"status"`
	}
	body = call(t, w, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/tasks/"+id, nil, &task)
	return task.Status, body
}

func waitTask(t *testing.T, w *testbed.World, id, want string) {
	t.Helper()
	testbed.Until(t, "task "+id+" to be "+want, patience, func() string {
		got, body := taskStatus(t, w, id)
		if got == want {
			return ""
		}
		return body[:min(len(body), 1500)]
	})
}

// pair pairs a phone with the code vornikctl prints.
func pair(t *testing.T, w *testbed.World) *hermes.Phone {
	t.Helper()
	out := ctl(t, w, "pair-device", "--label", "Example phone")
	m := regexp.MustCompile(`Pairing code:\s+(\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no code in:\n%s", out)
	}
	p := hermes.NewPhone(w.URL)
	if err := p.Pair(strings.ReplaceAll(m[1], "-", "")); err != nil {
		t.Fatal(err)
	}
	return p
}

// companion calls a tool as a connected assistant does.
func companion(t *testing.T, w *testbed.World, key, tool string, args map[string]any) string {
	t.Helper()
	status, body := w.CallAs(t, key, http.MethodPost, "/api/v1/mcp/companion", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}}, nil)
	var r struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil || status != http.StatusOK || r.Result.IsError || len(r.Result.Content) == 0 {
		t.Fatalf("%s: HTTP %d: %s", tool, status, body)
	}
	return r.Result.Content[0].Text
}

type execution struct {
	ID     string `json:"executionId"`
	TaskID string `json:"taskId"`
	Status string `json:"status"`
}

// lastExecution is the newest run of a task.
func lastExecution(t *testing.T, w *testbed.World, task string) (x execution, count int) {
	t.Helper()
	var list struct{ Executions []execution }
	call(t, w, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/executions?pageSize=100", nil, &list)
	for _, e := range list.Executions { // newest first
		if e.TaskID == task {
			if count++; count == 1 {
				x = e
			}
		}
	}
	return x, count
}

// waitApproval waits until the task stands at its approval step: the task is
// PENDING there and its run PAUSED.
func waitApproval(t *testing.T, w *testbed.World, task string) {
	t.Helper()
	testbed.Until(t, "task "+task+" to wait for an approval", patience, func() string {
		if x, _ := lastExecution(t, w, task); x.Status != "PAUSED" {
			return "its run is " + x.Status
		}
		return ""
	})
}

// approve grants a waiting approval step: a person resumes the run.
func approve(t *testing.T, w *testbed.World, task string) {
	t.Helper()
	x, _ := lastExecution(t, w, task)
	call(t, w, http.MethodPost, "/api/v1/executions/"+x.ID+"/resume", map[string]any{}, nil)
}
