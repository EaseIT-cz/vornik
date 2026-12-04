//go:build e2e_http
// +build e2e_http

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// GitHub #978 (deploy idle gate design §13.3, amendment 2026-12-03): a
// managed upgrade starts the new version held and refuses it on any doctor
// ERROR. The old version's graceful stop releases its leader locks
// (expires_at = NOW()), and a held daemon runs no elector, so every row reads
// EXPIRED. On vornik-cloud staging (2026-12-01) daemon_leader_locks_health
// called that an ERROR and every upgrade rolled back. Reproduced here with
// the real daemon: run unheld, stop, start held, ask doctor.
func TestHeldStart978_ReleasedLeaderLocksAreNotADoctorErrorWhileHeld(t *testing.T) {
	sock, msgs := notifyListener(t)
	d := layout879(t)
	d.env = []string{"NOTIFY_SOCKET=" + sock}
	d.start(t)
	waitReady586(t, d, msgs)

	// The electors write their rows once the work loop runs.
	deadline := time.Now().Add(60 * time.Second)
	for {
		if st, msg := leaderLockCheck978(t, d); st == "OK" && !strings.Contains(msg, "no leader-lock rows") {
			break
		}
		if time.Now().After(deadline) {
			st, msg := leaderLockCheck978(t, d)
			t.Fatalf("precondition: no leader-lock rows after 60 s unheld (%s: %s)\n%s", st, msg, d.log())
		}
		time.Sleep(time.Second)
	}

	d.stop(t) // SIGTERM: each elector releases its row
	writeMarker586(t, d)
	d.start(t)
	waitReady586(t, d, msgs)
	if code, m := readyz586(t, d); code != http.StatusServiceUnavailable || m["status"] != "held" {
		t.Fatalf("/readyz = %d %v, want 503 held", code, m)
	}
	st, msg := leaderLockCheck978(t, d)
	if st == "ERROR" {
		t.Fatalf("daemon_leader_locks_health is ERROR while held, which rolls back every managed upgrade: %s", msg)
	}
	if !strings.Contains(msg, "held") {
		t.Fatalf("the check must say the rows are expected while held, got %s: %s", st, msg)
	}
}

// leaderLockCheck978 runs doctor and returns daemon_leader_locks_health.
func leaderLockCheck978(t *testing.T, d *daemon879) (string, string) {
	t.Helper()
	code, body := d.do(t, http.MethodPost, "/api/v1/doctor", "")
	if code != http.StatusOK {
		t.Fatalf("doctor = %d %s", code, body)
	}
	var report struct {
		Checks []struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(body), &report); err != nil {
		t.Fatalf("doctor body: %v: %s", err, body)
	}
	for _, c := range report.Checks {
		if c.Name == "daemon_leader_locks_health" {
			return c.Status, c.Message
		}
	}
	t.Fatalf("doctor has no daemon_leader_locks_health check: %s", body)
	return "", ""
}
