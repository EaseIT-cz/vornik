package taskstatus

// GitHub #1102: Telegram printed LEASED and WAITING_FOR_CHILDREN where the
// console said "Starting" and "Waiting on subtasks".

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestLabels_1102(t *testing.T) {
	for _, c := range []struct{ status, label, model, ended string }{
		{"PENDING", "Pending", "PENDING", ""},
		{"QUEUED", "Queued", "QUEUED", ""},
		{"LEASED", "Starting", "Starting (LEASED)", ""},
		{"RUNNING", "Running", "RUNNING", ""},
		{"WAITING_FOR_CHILDREN", "Waiting on subtasks", "Waiting on subtasks (WAITING_FOR_CHILDREN)", ""},
		{"AWAITING_APPROVAL", "Waiting for approval", "Waiting for approval (AWAITING_APPROVAL)", ""},
		{"AWAITING_INPUT", "Waiting for your answer", "Waiting for your answer (AWAITING_INPUT)", ""},
		{"AWAITING_EXTERNAL", "Waiting on a reply", "Waiting on a reply (AWAITING_EXTERNAL)", ""},
		{"PAUSED", "Paused", "PAUSED", ""},
		{"COMPLETED", "Completed", "COMPLETED", "Completed"},
		{"CLOSED", "Closed", "CLOSED", "Closed"},
		{"FAILED", "Failed", "FAILED", "Failed"},
		{"CANCELLED", "Cancelled", "CANCELLED", "Cancelled"},
		{"SOME_NEW_STATE", "Some new state", "SOME_NEW_STATE", ""},
		{"", "", "", ""},
	} {
		if got := Label(c.status); got != c.label {
			t.Errorf("Label(%q) = %q, want %q", c.status, got, c.label)
		}
		if got := ForModel(c.status); got != c.model {
			t.Errorf("ForModel(%q) = %q, want %q", c.status, got, c.model)
		}
		if got := EndedNote("%s", c.status); got != c.ended {
			t.Errorf("EndedNote(%q) = %q, want %q", c.status, got, c.ended)
		}
	}
}

// TestChatSurfacesPrintNoRawTaskStatus_1102 refuses a formatted chat string
// that takes a task's status without this package. It is a tripwire, not a
// proof: it reads one line at a time (Sprintf, Fprintf, WriteString) and
// knows a task by its usual variable names, because executions, reminders
// and HTTP answers have a .Status too.
func TestChatSurfacesPrintNoRawTaskStatus_1102(t *testing.T) {
	raw := regexp.MustCompile(`\b(?:Sprintf|Fprintf|WriteString)\(.*\b(?:t|task|tk|fresh|child|parent|root|leaf|after)\.Status\b`)
	named := regexp.MustCompile(`(?:taskstatus\.\w+|RefusalReasonInWords)\((?:"[^"]*",\s*)?[\w.]+(?:,\s*\w+)?\)`)
	files := []string{"../chat/parser.go", "../dispatcher/tools.go", "../service/container_chat_completion.go"}
	for _, dir := range []string{"telegram", "slack", "email", "github", "webchat", "steering"} {
		m, err := filepath.Glob("../" + dir + "/*.go")
		if err != nil {
			t.Fatal(err)
		}
		if len(m) == 0 {
			t.Errorf("no Go files in internal/%s; the scan no longer matches the channels", dir)
		}
		files = append(files, m...)
	}
	examined, calls := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		examined++
		for i, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, "printf(") && !strings.Contains(line, "WriteString(") {
				continue
			}
			calls++
			if raw.MatchString(named.ReplaceAllString(line, "words")) {
				t.Errorf("%s:%d prints a raw task status; use taskstatus.Label (a person reads it) or ForModel (a model does): %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
	t.Logf("examined %d formatted strings in %d files", calls, examined)
}
