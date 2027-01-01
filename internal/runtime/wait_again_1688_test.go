package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// GitHub #1688, 2026-12-30: at a stop, systemd sends SIGTERM to every process
// of the service, so `podman wait` ended seconds before the executor paused its
// runs. The step counted as failed although its container ran on: 6 of 6 tasks
// running at two upgrades failed.
func TestWaitForExit1688_AKilledWaitWhileTheContainerRunsWaitsAgain(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	m := &Manager{podmanPath: writeFakePodman(t, `#!/usr/bin/env bash
case "$1" in
wait)
  echo wait >>"`+calls+`"
  [ "$(wc -l <"`+calls+`")" = 1 ] && kill -TERM $$
  echo 7 ;;
inspect) echo '[{"Id":"c1","Name":"c1","State":{"Status":"running","Running":true}}]' ;;
esac
`)}
	code, err := m.WaitForExit(context.Background(), "c1", 20*time.Second)
	if err != nil || code != 7 {
		t.Fatalf("got exit %d, %v; want the container's own exit 7", code, err)
	}
}

// Found on a real install, 2026-12-30: the stop also ends the container's
// conmon, so the container is gone when the wait fails. The step was recorded as
// failed and started again in the last seconds of the service.
func TestWaitForExit1688_AContainerEndedByTheStopIsInterrupted(t *testing.T) {
	for name, wait := range map[string]string{"no exit code": "exit 1", "killed": "echo 137", "code of a lost conmon": "echo 255"} {
		t.Run(name, func(t *testing.T) {
			m := &Manager{podmanPath: writeFakePodman(t, `#!/usr/bin/env bash
case "$1" in
wait) `+wait+` ;;
inspect) echo '[{"Id":"c1","Name":"c1","State":{"Status":"exited","Running":false}}]' ;;
esac
`)}
			// The stop's signals have no order: the news may come after the end.
			time.AfterFunc(200*time.Millisecond, m.BeginShutdown)
			_, err := m.WaitForExit(context.Background(), "c1", 20*time.Second)
			if !errors.Is(err, ErrServiceStopping) {
				t.Fatalf("got %v; want ErrServiceStopping", err)
			}
		})
	}
}

// Without a stop, an agent that is killed or fails has failed.
func TestWaitForExit1688_AFailureWithoutAStopIsAFailure(t *testing.T) {
	for _, code := range []int{1, 137} {
		m := &Manager{podmanPath: writeFakePodman(t, fmt.Sprintf("#!/usr/bin/env bash\n[ \"$1\" = wait ] && echo %d\nexit 0\n", code))}
		if got, err := m.WaitForExit(context.Background(), "c1", 20*time.Second); err != nil || got != code {
			t.Errorf("got %d, %v; want %d", got, err, code)
		}
	}
}

// An agent that finished in the grace has finished.
func TestWaitForExit1688_ASuccessDuringTheStopIsASuccess(t *testing.T) {
	m := &Manager{podmanPath: writeFakePodman(t, "#!/usr/bin/env bash\n[ \"$1\" = wait ] && echo 0\nexit 0\n")}
	m.BeginShutdown()
	if code, err := m.WaitForExit(context.Background(), "c1", 20*time.Second); err != nil || code != 0 {
		t.Fatalf("got %d, %v; want 0", code, err)
	}
}

// A wait that never works still ends as the failure it is.
func TestWaitForExit1688_AWaitThatKeepsFailingIsAFailure(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	m := &Manager{podmanPath: writeFakePodman(t, `#!/usr/bin/env bash
case "$1" in
wait) echo wait >>"`+calls+`"; exit 125 ;;
inspect) echo '[{"Id":"c1","Name":"c1","State":{"Status":"running","Running":true}}]' ;;
esac
`)}
	_, err := m.WaitForExit(context.Background(), "c1", 20*time.Second)
	if err == nil || !strings.Contains(err.Error(), "podman wait failed") {
		t.Fatalf("got %v; want podman wait failed", err)
	}
	b, _ := os.ReadFile(calls)
	if n := strings.Count(string(b), "wait"); n != waitTries {
		t.Errorf("podman wait ran %d times, want %d", n, waitTries)
	}
}
