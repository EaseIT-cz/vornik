package hostdoctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Found on the live system on 2026-12-26: under a busy disk podman info took
// longer than the check waits, and the doctor said "podman info failed", an
// error without a reason, about a healthy podman.
func TestCheckPodmanConfig_SlowIsNotBroken(t *testing.T) {
	dir := t.TempDir()
	podman := func(script string) {
		if err := os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	old := podmanInfoLimit
	t.Cleanup(func() { podmanInfoLimit = old })
	podmanInfoLimit = 200 * time.Millisecond
	podman("exec sleep 30")
	got := (&Checker{}).checkPodmanConfig(context.Background())
	if got.Status != "WARNING" || !strings.Contains(got.Message, "did not answer within") {
		t.Errorf("a slow podman: %+v", got)
	}

	podmanInfoLimit = 10 * time.Second
	podman("exit 125") // fails and says nothing
	got = (&Checker{}).checkPodmanConfig(context.Background())
	if got.Status != "ERROR" || !strings.Contains(got.Message, "exit status 125") {
		t.Errorf("a broken podman: %+v", got)
	}
}
