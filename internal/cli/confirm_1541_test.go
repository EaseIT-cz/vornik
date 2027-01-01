package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func withStdin1541(t *testing.T, text string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, text)
	_ = w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; _ = r.Close() })
}

func reminderServer(t *testing.T, status string) *int {
	t.Helper()
	deleted := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted++
			w.WriteHeader(http.StatusNoContent)
			return
		}
		e := reminderEntry{ID: "rem_20261227100000_0123456789abcdef", Status: status, Content: "x", OperatorID: "telegram:1234567890123", ProjectID: "a-long-project-name"}
		if strings.HasSuffix(r.URL.Path, "/reminders") {
			_ = json.NewEncoder(w).Encode(reminderListResponse{Entries: []reminderEntry{e}})
			return
		}
		_ = json.NewEncoder(w).Encode(e)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "sk-dev")
	resetReminderFlags()
	t.Cleanup(resetReminderFlags)
	return &deleted
}

// GitHub #1541: `reminders delete --json` mixed its question into the JSON, and
// without an answer (a script) it exited 0 as if the reminder were gone.
func TestRemindersDelete1541_QuestionAndExitCode(t *testing.T) {
	for _, tc := range []struct {
		name, stdin string
		deleted     int
		err         string
	}{
		{"yes", "y\n", 1, ""},
		{"no", "n\n", 0, "nothing was changed"},
		{"no input", "", 0, "--yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deleted := reminderServer(t, "pending")
			remindersDeleteJSON = true
			withStdin1541(t, tc.stdin)
			out, err := captureStdoutFunc(t, func() error { return runRemindersDelete(remindersDeleteCmd, []string{"rem_1"}) })
			if *deleted != tc.deleted {
				t.Errorf("deleted %d, want %d", *deleted, tc.deleted)
			}
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("err = %v, want %q", err, tc.err)
			}
			if out != "" && !json.Valid([]byte(out)) {
				t.Errorf("stdout is not JSON: %q", out)
			}
		})
	}
}

// The id in the list is the one that show, cancel and pause need.
func TestRemindersList1541_WholeID(t *testing.T) {
	reminderServer(t, "pending")
	out, err := captureStdoutFunc(t, func() error { return runRemindersList(remindersListCmd, nil) })
	if err != nil || !strings.Contains(out, "rem_20261227100000_0123456789abcdef") {
		t.Errorf("err=%v out:\n%s", err, out)
	}
}

func TestRemindersCancel1541_SaysWhenNothingWasCancelled(t *testing.T) {
	reminderServer(t, "fired")
	out, err := captureStdoutFunc(t, func() error { return runRemindersCancel(remindersCancelCmd, []string{"rem_1"}) })
	if err != nil || strings.Contains(out, "Cancelled") || !strings.Contains(out, "already fired") {
		t.Errorf("err=%v out=%q", err, out)
	}
}

// A person at a terminal is asked before what cannot be undone; a script is not.
func TestConfirmOnTerminal1541(t *testing.T) {
	old := stdinIsTerminal
	t.Cleanup(func() { stdinIsTerminal = old })
	for _, tc := range []struct {
		terminal, yes bool
		stdin         string
		ok            bool
	}{
		{true, false, "n\n", false}, {true, false, "y\n", true}, {true, true, "", true}, {false, false, "", true},
	} {
		stdinIsTerminal = func(io.Reader) bool { return tc.terminal }
		withStdin1541(t, tc.stdin)
		if err := confirmOnTerminal(tc.yes, "Sure?"); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestListsSayThatTheyMayBeCut1541(t *testing.T) {
	reminderServer(t, "pending")
	for limit, want := range map[int]bool{1: true, 50: false} {
		remindersListLimit = limit
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stderr
		os.Stderr = w
		_, runErr := captureStdoutFunc(t, func() error { return runRemindersList(remindersListCmd, nil) })
		os.Stderr = old
		_ = w.Close()
		said, _ := io.ReadAll(r)
		if runErr != nil || strings.Contains(string(said), "there may be more") != want {
			t.Errorf("limit %d: err=%v stderr=%q", limit, runErr, said)
		}
	}
}
