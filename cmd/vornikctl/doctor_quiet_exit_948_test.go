package main

// #948: `vornikctl doctor` with a WARNING printed its report, then "Error:"
// with nothing after it and the whole usage text, so a fresh install's first
// check read as a crash (clean Fedora 45 VM, 2026-11-28). The quiet exit
// (an error with an empty message) now silences cobra's lines.
// Design: 2026-08-26-doctor-skipped-vs-ok-design.md, Amendment 2026-11-28.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDoctor948_WarningsExitOneWithoutErrorOrUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/doctor" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"checks":[{"name":"pricing_coverage","status":"WARNING","message":"1 model not priced"}],"summary":"1 issues found"}`))
	}))
	defer srv.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=TestMain")
	cmd.Env = append(os.Environ(),
		"SWARMCTL_TEST_MAIN=1",
		"SWARMCTL_TEST_ARGS=doctor",
		"VORNIK_API_URL="+srv.URL,
		"VORNIK_API_KEY=test-key",
	)
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if code != 1 {
		t.Errorf("doctor with a WARNING exited %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "1 issues found") {
		t.Errorf("the report is missing:\n%s", out)
	}
	for _, bad := range []string{"Error:", "Usage:"} {
		if strings.Contains(out, bad) {
			t.Errorf("doctor's findings exit printed %q, which reads as a crash:\n%s", bad, out)
		}
	}
}
