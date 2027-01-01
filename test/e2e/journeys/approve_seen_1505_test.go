//go:build e2e_journeys

package journeys

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/test/e2e/testbed"
)

// A repeated approval does not approve the next step. The console and a client
// that say which step they saw get 409 when another one waits; a client that
// does not say it approves what waits, as before. Each approval leaves a record
// with the person's name; until then a step's approval left none. Found on a real daemon,
// 2026-12-26 (GitHub #1505): the second call released the second step.
func TestARepeatedApprovalApprovesNoOtherStep(t *testing.T) {
	t.Parallel()
	twice := strings.Replace(steps(true), "    on_success: work\n    on_fail: failed\n",
		"    on_success: second\n    on_fail: failed\n  second:\n    type: approval\n    on_success: work\n    on_fail: failed\n", 1)
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"workflows/e2e-steps.md": twice}})
	person := w.SignIn(t, testbed.Administrator)
	id := w.CreateTask(t, testbed.Shop, "Two approvals.", "e2e-steps")
	waits := func(step string) {
		t.Helper()
		waitApproval(t, w, id)
		testbed.Until(t, "the approval of "+step, patience, func() string {
			if _, page := w.Get(t, person, "/ui/tasks/"+id+"/live"); !strings.Contains(page, `"initialApprovalStep": "`+step+`"`) {
				return "the live page does not name it"
			}
			return ""
		})
	}
	x, _ := lastExecution(t, w, id)
	resume := func(body any, want int, says string) {
		t.Helper()
		status, answer := w.Call(t, http.MethodPost, "/api/v1/executions/"+x.ID+"/resume", body, nil)
		if status != want || !strings.Contains(answer, says) {
			t.Errorf("resume with %v: HTTP %d: %s; want %d and %q", body, status, answer, want, says)
		}
	}
	seen := map[string]any{"step_id": "approve"}
	waits("approve")
	x, _ = lastExecution(t, w, id)
	resume(map[string]any{"step_id": ""}, http.StatusConflict, "approve")
	resume(map[string]any{"step_id": 7}, http.StatusBadRequest, "JSON")
	resume(seen, http.StatusOK, "")
	waits("second")
	resume(seen, http.StatusConflict, "second")
	waits("second")
	resume(nil, http.StatusOK, "") // without a step: whatever waits
	w.WaitTask(t, id, "COMPLETED")
	resume(map[string]any{"step_id": "second"}, http.StatusConflict, "")
	resume(nil, http.StatusBadRequest, "")
	for _, step := range []string{"approve", "second"} {
		var all, named int
		if err := w.DB(t).QueryRow("SELECT COUNT(*), COUNT(NULLIF(author_id, '')) FROM task_messages WHERE task_id = ? AND content = ?",
			id, "step "+step+" approved by operator").Scan(&all, &named); err != nil {
			t.Fatal(err)
		}
		if all != 1 || named != 1 {
			t.Errorf("step %s: %d records of its approval, %d with a name; want one with a name", step, all, named)
		}
	}
}

// A workflow that comes back to its approval step waits for a new decision: a
// late repeat of the first approval, with what the page showed then, does not
// approve the second visit. Found by reading the code, 2026-12-26 (GitHub #1508).
func TestALateRepeatDoesNotApproveTheNextVisit(t *testing.T) {
	t.Parallel()
	loop := strings.NewReplacer("    on_success: done\n", "    on_success: approve\n",
		"maxStepVisits: 2\nmaxIterations: 6", "maxStepVisits: 9\nmaxIterations: 20").Replace(steps(true)) // a wait and its approval are two visits
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"workflows/e2e-steps.md": loop}})
	person := w.SignIn(t, testbed.Administrator)
	id := w.CreateTask(t, testbed.Shop, "Approve every round.", "e2e-steps")
	shown := regexp.MustCompile(`"initialApprovalStep": "approve", "initialWaitingSince": "([^"]+)"`)
	visit := func(before string) (since string) {
		t.Helper()
		testbed.Until(t, "the next wait for an approval", patience, func() string {
			_, page := w.Get(t, person, "/ui/tasks/"+id+"/live")
			m := shown.FindStringSubmatch(page)
			if m == nil || m[1] == before {
				return "the live page shows no new wait"
			}
			since = m[1]
			return ""
		})
		return since
	}
	first := visit("")
	x, _ := lastExecution(t, w, id)
	resume := func(since string, want int) {
		t.Helper()
		status, answer := w.Call(t, http.MethodPost, "/api/v1/executions/"+x.ID+"/resume", map[string]any{"step_id": "approve", "waiting_since": since}, nil)
		if status != want {
			t.Errorf("approve the wait since %s: HTTP %d: %s; want %d", since, status, answer, want)
		}
	}
	resume(first, http.StatusOK)
	second := visit(first)
	resume(first, http.StatusConflict)
	if now := visit(""); now != second {
		t.Errorf("the refused call moved the wait from %s to %s", second, now)
	}
	resume(second, http.StatusOK)
}

// An approval or a rejection with a Telegram button leaves the record that the
// console and the API leave, with the person's name. Found 2026-12-26 (GitHub
// #1505): it left none.
func TestATelegramButtonIsRecorded(t *testing.T) {
	t.Parallel()
	const person = int64(4711)
	tg := testbed.NewTelegram(t)
	w := testbed.Start(t, testbed.Options{Env: tg.Env, Config: func(c string) string {
		return strings.Replace(c, "telegram:\n  enabled: false\n", fmt.Sprintf("telegram:\n  enabled: true\n  bot_token: \"1:e2e\"\n  allowed_users:\n    \"%d\": true\n", person), 1)
	}})
	for verb, c := range map[string]struct{ end, record string }{
		"approve": {"COMPLETED", "task approved by operator"},
		"reject":  {"CANCELLED", "task rejected by operator"},
	} {
		id, status, body := ask(t, w, testbed.Shop, "", verb)
		if status >= 300 {
			t.Fatalf("create: HTTP %d: %s", status, body)
		}
		w.WaitTask(t, id, "COMPLETED")
		putBack(t, w, id, "AWAITING_APPROVAL")
		tg.Tap(person, "steer:"+verb+":"+id)
		w.WaitTask(t, id, c.end)
		testbed.Until(t, "the record of "+verb, patience, func() string {
			var n int
			if err := w.DB(t).QueryRow("SELECT COUNT(*) FROM task_messages WHERE task_id = ? AND content = ? AND author_id = ?", id, c.record, fmt.Sprintf("tg:%d", person)).Scan(&n); err != nil {
				return err.Error()
			}
			if n != 1 {
				return fmt.Sprintf("%d records", n)
			}
			return ""
		})
	}
}
