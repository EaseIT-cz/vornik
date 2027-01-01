package main

// GitHub #969 (found 2026-11-30 in the #968 design review, review 810a N2): a
// runtime error, such as `vornikctl config reload` against a daemon that
// answers 500, printed "Error: ..." and then the command's whole usage text,
// which reads as if the user mistyped the command. A runtime error now prints
// only "error: <message>"; a usage error (an unknown flag) still prints the
// usage text. Design: 2026-08-26-doctor-skipped-vs-ok-design.md, amendment
// 2026-12-02.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func runVornikctl969(t *testing.T, apiURL string, args string) string { // args: semicolon-separated, as the harness splits them
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=TestMain")
	cmd.Env = append(os.Environ(), "SWARMCTL_TEST_MAIN=1", "SWARMCTL_TEST_ARGS="+args,
		"VORNIK_API_URL="+apiURL, "VORNIK_API_KEY=test-key")
	raw, _ := cmd.CombinedOutput()
	return string(raw)
}

func TestCLI969_ARuntimeErrorPrintsNoUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
	}))
	defer srv.Close()
	out := runVornikctl969(t, srv.URL, "config;reload")
	// Once: cobra printed "Error: ..." and main the same again (#1541).
	if n := strings.Count(strings.ToLower(out), "error: "); n != 1 {
		t.Fatalf("a failed reload printed its error %d times, want once:\n%s", n, out)
	}
	if strings.Contains(out, "Usage:") {
		t.Fatalf("a runtime error printed the usage text, as if the command were mistyped:\n%s", out)
	}
	// A usage error keeps the usage text.
	out = runVornikctl969(t, srv.URL, "config;reload;--no-such-flag")
	if !strings.Contains(out, "Usage:") {
		t.Fatalf("an unknown flag printed no usage text:\n%s", out)
	}
}
