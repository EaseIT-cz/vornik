//go:build e2e_http
// +build e2e_http

package e2e_test

// GitHub #909 item 6 (deploy idle gate design §13.8 item 6, GitHub #586):
// the held start through the real binary and service.Run, with a clean
// environment, playing systemd's half with a NOTIFY_SOCKET. With a marker:
// READY=1 is sent while held, /readyz answers held, a task is refused, the
// doctor still answers, and a restart comes back held; the release starts
// the work loop, so a submitted task leaves QUEUED. Without a marker: an
// ordinary start (regression).
//
// Found at: review (design §13.8 lists the executor-e2e item; the user would
// observe a held daemon at e2e-lane), so the test is at e2e-lane.
//
// Not covered here: a task COMPLETING after the release needs an agent
// runtime in the lane, which this one has not; the test asserts the
// scheduler leases the task, the first step of the work loop the hold
// stops. The held-start unit and integration tests cover the rest.

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// notifyListener is the NOTIFY_SOCKET systemd would hand the daemon.
func notifyListener(t *testing.T) (string, <-chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "n586") // a unix socket path is limited to 108 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "notify")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	msgs := make(chan string, 16)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, _, err := conn.ReadFromUnix(buf)
			if err != nil {
				close(msgs)
				return
			}
			msgs <- string(buf[:n])
		}
	}()
	return path, msgs
}

func waitReady586(t *testing.T, d *daemon879, msgs <-chan string) {
	t.Helper()
	deadline := time.After(120 * time.Second)
	for {
		select {
		case m, ok := <-msgs:
			if !ok {
				t.Fatalf("the notify socket closed:\n%s", d.log())
			}
			if strings.Contains(m, "READY=1") {
				return
			}
		case <-d.exited:
			t.Fatalf("the daemon exited before READY=1:\n%s", d.log())
		case <-deadline:
			t.Fatalf("no READY=1 within 120 s:\n%s", d.log())
		}
	}
}

func writeMarker586(t *testing.T, d *daemon879) {
	t.Helper()
	dir := filepath.Join(d.work, "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"hold_id":"e2e-586","created_at":%q,"reason":"e2e held start"}`, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "start-held"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readyz586(t *testing.T, d *daemon879) (int, map[string]any) {
	t.Helper()
	code, body := d.do(t, http.MethodGet, "/readyz", "")
	var m map[string]any
	_ = json.Unmarshal([]byte(body), &m)
	return code, m
}

func submitTask586(t *testing.T, d *daemon879) (int, string) {
	t.Helper()
	return d.do(t, http.MethodPost, "/api/v1/projects/"+e2eStaticProject+"/tasks",
		`{"taskType":"research","workflowId":"`+e2eStaticProject+`-wf","context":{"prompt":"held start e2e"}}`)
}

func TestHeldStart586_TheRealDaemonStartsHeldAndReleases(t *testing.T) {
	sock, msgs := notifyListener(t)
	d := layout879(t)
	d.env = []string{"NOTIFY_SOCKET=" + sock}
	writeMarker586(t, d)
	d.start(t)
	waitReady586(t, d, msgs)

	if code, m := readyz586(t, d); code != http.StatusServiceUnavailable || m["status"] != "held" {
		t.Fatalf("/readyz while held = %d %v, want 503 held", code, m)
	}
	if code, body := submitTask586(t, d); code != http.StatusServiceUnavailable {
		t.Fatalf("a task POST while held = %d %s, want 503", code, body)
	}
	// The doctor run is a POST; without fix=true it writes nothing, and the
	// gate lets it through while held (HoldAllowed, §13.11.2).
	if code, body := d.do(t, http.MethodPost, "/api/v1/doctor", ""); code != http.StatusOK {
		t.Fatalf("the doctor while held = %d %s, want 200", code, body)
	}

	// Stop without a release, start again: still held (§13.1).
	d.stop(t)
	d.start(t)
	waitReady586(t, d, msgs)
	if code, m := readyz586(t, d); code != http.StatusServiceUnavailable || m["status"] != "held" {
		t.Fatalf("/readyz after a restart without a release = %d %v, want 503 held", code, m)
	}

	if code, body := d.do(t, http.MethodDelete, "/api/v1/daemon/hold", ""); code != http.StatusOK {
		t.Fatalf("the release = %d %s\n%s", code, body, d.log())
	}
	if _, err := os.Stat(filepath.Join(d.work, "data", "start-held")); !os.IsNotExist(err) {
		t.Fatalf("the marker is still on disk after the release (stat err %v)", err)
	}
	if _, m := readyz586(t, d); m["status"] == "held" {
		t.Fatalf("/readyz after the release still says held: %v", m)
	}
	code, body := submitTask586(t, d)
	if code != http.StatusCreated && code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("a task POST after the release = %d %s", code, body)
	}
	var task struct {
		ID     string `json:"id"`
		TaskID string `json:"taskId"`
	}
	_ = json.Unmarshal([]byte(body), &task)
	id := task.ID
	if id == "" {
		id = task.TaskID
	}
	if id == "" {
		t.Fatalf("no task id in %s", body)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, tb := d.do(t, http.MethodGet, "/api/v1/projects/"+e2eStaticProject+"/tasks/"+id, "")
		var got struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal([]byte(tb), &got)
		if got.Status != "" && got.Status != "QUEUED" {
			return // the work loop leased it
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task stayed %q for 60 s after the release: the work loop did not start\n%s", got.Status, d.log())
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func TestHeldStart586_NoMarkerIsAnOrdinaryStart(t *testing.T) {
	sock, msgs := notifyListener(t)
	d := layout879(t)
	d.env = []string{"NOTIFY_SOCKET=" + sock}
	d.start(t)
	waitReady586(t, d, msgs)
	// This lane's chat endpoint is a dummy, so /readyz can say not-ready on
	// its chat check; what matters is that it is not held.
	if _, m := readyz586(t, d); m["status"] == "held" {
		t.Fatalf("/readyz without a marker says held: %v", m)
	}
	if code, body := submitTask586(t, d); code == http.StatusServiceUnavailable {
		t.Fatalf("a task POST without a marker was refused: %s", body)
	}
}
