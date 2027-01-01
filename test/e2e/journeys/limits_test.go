//go:build e2e_journeys

package journeys

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// capped is a project of its own with a money limit.
func capped(id, budget string) string {
	return fmt.Sprintf("projectId: %q\ndisplayName: %q\nswarmId: e2e-swarm\ndefaultWorkflowId: %s\nmaxConcurrentTasks: 4\nbudget:\n%s",
		id, id, testbed.WorkflowAnswer, budget)
}

// spend books money that the project spent before.
func spend(t *testing.T, w *testbed.World, project string, usd float64) {
	t.Helper()
	if _, err := w.DB(t).Exec(`INSERT INTO task_llm_usage (id, project_id, role, model, cost_usd, recorded_at) VALUES (?, ?, 'earlier-work', ?, ?, ?)`,
		fmt.Sprintf("earlier-%d", time.Now().UnixNano()), project, testbed.ModelName, usd, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")); err != nil {
		t.Fatal(err)
	}
}

// ask creates a task, whatever the answer is.
func ask(t *testing.T, w *testbed.World, project, workflow, key string) (id string, status int, body string) {
	t.Helper()
	var made struct{ TaskID string }
	status, body = w.Call(t, http.MethodPost, "/api/v1/projects/"+project+"/tasks", map[string]any{
		"taskType": "request", "workflowId": workflow, "idempotencyKey": key, "context": map[string]string{"prompt": "Ring the bell"}}, &made)
	return made.TaskID, status, body
}

// A request that a client sends several times at once with one idempotency key
// makes one task, and holds the money of one. The repeats that lost the race
// kept theirs for 6 hours, so a project far below its limit refused all work:
// of 10 requests at once, 8 reservations of $1 stayed. Found 2026-12-26.
func TestARepeatedRequestHoldsNoMoney(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"projects/till.yaml": capped("till", "  daily_hard_usd: 50\n")}})
	for round := range 5 { // the repeats have to overtake one another
		var all sync.WaitGroup
		for range 10 {
			all.Go(func() { ask(t, w, "till", "", fmt.Sprintf("bell-%d", round)) })
		}
		all.Wait()
	}
	testbed.Until(t, "the finished work to hold no money", time.Minute, func() string {
		var held, open int
		if err := w.DB(t).QueryRow(`SELECT (SELECT count(*) FROM budget_reservations WHERE settled_at IS NULL),
			(SELECT count(*) FROM tasks WHERE status <> 'COMPLETED')`).Scan(&held, &open); err != nil {
			return err.Error()
		}
		if held == 0 && open == 0 {
			return ""
		}
		return fmt.Sprintf("%d reservations, %d open tasks", held, open)
	})
}

// "A message does not end a sleep at a limit; a higher limit does" (guides,
// Missions). The higher limit on the mission's page did not: the mission slept
// until the next UTC day. Found 2026-12-26.
func TestAHigherMoneyLimitWakesTheMission(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"projects/till.yaml": capped("till", "  daily_hard_usd: 2\n")}})
	spend(t, w, "till", 3)
	id := w.StartMission(t, "till", "Keep the till right.")
	path := "/api/v1/projects/till/missions/" + id
	var m struct {
		NotBefore *time.Time
		Notice    string
		Messages  []struct{ Content string }
	}
	look := func() { m.NotBefore, m.Messages = nil, nil; call(t, w, http.MethodGet, path, nil, &m) }
	testbed.Until(t, "the mission to sleep at the limit", time.Minute, func() string {
		if look(); m.NotBefore == nil {
			return "it does not sleep"
		}
		return ""
	})
	person := w.SignIn(t, testbed.Administrator)
	_, page := w.Get(t, person, "/ui/missions/till/"+id+"?tab=rules")
	was := regexp.MustCompile(`name="stage" value="money"[^\x00]*?name="was" value="([^"]*)"`).FindStringSubmatch(page)
	if was == nil {
		t.Fatalf("the page has no form for the money limit: %s", page)
	}
	form := url.Values{"was": {html.UnescapeString(was[1])}, "stage": {"money"}, "daily_usd": {"20"}, "monthly_usd": {""}, "confirm": {"1"}}
	if status, page := w.Post(t, person, "/ui/missions/till/"+id+"/rules", form); status != http.StatusSeeOther {
		t.Fatalf("raise the limit: HTTP %d: %s", status, page)
	}
	testbed.Until(t, "the mission to go on", time.Minute, func() string {
		if look(); m.NotBefore != nil || len(m.Messages) == 0 || strings.Contains(m.Notice, "sleeps") {
			return m.Notice
		}
		return ""
	})
}

// painted counts the marks that the tools of a run left in a file.
func painted(file string) int {
	b, _ := os.ReadFile(file)
	return strings.Count(string(b), "x")
}

// marks is a tool call that leaves a mark; n makes each call another one.
func marks(file string, n int) testbed.Step {
	return testbed.Step{ToolSuffix: "run_shell", Args: map[string]any{"command": fmt.Sprintf("echo x >> %s # %d", file, n)}}
}

// calls is how many model calls a task has paid for.
func calls(t *testing.T, w *testbed.World, task string) (n int) {
	t.Helper()
	if err := w.DB(t).QueryRow("SELECT count(*) FROM task_llm_usage WHERE task_id = ?", task).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// putBack gives a finished task another status. The daemon writes the end of a
// task in more than one step, so it is done when the status stays.
func putBack(t *testing.T, w *testbed.World, task, status string) {
	t.Helper()
	testbed.Until(t, "task "+task+" to stay "+status, time.Minute, func() string {
		if _, err := w.DB(t).Exec("UPDATE tasks SET status = ? WHERE id = ?", status, task); err != nil {
			return err.Error()
		}
		time.Sleep(time.Second)
		if got, _ := w.TaskStatus(t, task); got != status {
			return got
		}
		return ""
	})
}

// openQuestion is the question a task waits with, "" when it has none.
func openQuestion(t *testing.T, w *testbed.World, task string) (id string) {
	t.Helper()
	if err := w.DB(t).QueryRow("SELECT COALESCE(open_checkpoint_id, '') FROM tasks WHERE id = ?", task).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// An agent that stops because the project's money runs out has not done its
// work, and its task says so. The task was COMPLETED, in the console, the API
// and vornikctl alike, with 3 of 5 parts done. Found 2026-12-26.
func TestUnfinishedWorkAtTheLimitIsNotCompleted(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "parts")
	var parts []testbed.Step
	for n := range 5 {
		parts = append(parts, marks(file, n))
	}
	w := testbed.Start(t, testbed.Options{
		Files:   map[string]string{"projects/till.yaml": capped("till", "  daily_hard_usd: 1.34\n  reservation_estimate_usd: 0.01\n")},
		Scripts: []testbed.Script{{Marker: "five parts", Steps: parts, Final: testbed.Answer("All five parts are done.")}},
	})
	w.Model.Usage.Prompt, w.Model.Usage.Completion = 40000, 1 // $0.08 a call
	spend(t, w, "till", 1)
	var made struct{ TaskID string }
	call(t, w, http.MethodPost, "/api/v1/projects/till/tasks", map[string]any{"taskType": "request",
		"context": map[string]string{"prompt": "Make the five parts"}}, &made)
	// It is tried again (BUDGET_BLOCKED is not final) until the limit itself is
	// reached; then it waits, or its attempts are used up.
	testbed.Until(t, "the task to stop at the limit", 2*time.Minute, func() string {
		got, _ := w.TaskStatus(t, made.TaskID)
		if got == "COMPLETED" {
			t.Fatalf("the task is COMPLETED with %d parts made in all its attempts", painted(file))
		}
		if got == "FAILED" || got == "AWAITING_INPUT" {
			return ""
		}
		return got
	})
	if _, reason := w.TaskStatus(t, made.TaskID); !strings.Contains(reason, "cost budget exhausted: the step stopped before its work was done") {
		t.Errorf("the task's reason: %s", reason)
	}
}

// No step starts once the project has spent its hard limit, whichever way the
// task comes back: the guide says that no work slips past the limit "through a
// side door". A retry and an approval each paid for more model calls. The task
// waits, goes on after a higher limit, and "abandon" cancels it. Found
// 2026-12-26.
func TestNoStepStartsAtTheLimit(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"projects/till.yaml": capped("till", "  daily_hard_usd: 10\n")}})
	person := w.SignIn(t, testbed.Administrator)
	var ids []string
	for _, key := range []string{"retried", "approved"} {
		id, status, body := ask(t, w, "till", "", key)
		if status >= 300 {
			t.Fatalf("create: HTTP %d: %s", status, body)
		}
		w.WaitTask(t, id, "COMPLETED")
		ids = append(ids, id)
	}
	retried, approved := ids[0], ids[1]
	putBack(t, w, retried, "FAILED")
	putBack(t, w, approved, "AWAITING_APPROVAL")
	spend(t, w, "till", 12)
	path := "/api/v1/projects/till/tasks/"
	for id, verb := range map[string]string{retried: "/retry", approved: "/approve"} {
		before := calls(t, w, id)
		call(t, w, http.MethodPost, path+id+verb, map[string]any{}, nil)
		w.WaitTask(t, id, "AWAITING_INPUT")
		if n := calls(t, w, id) - before; n != 0 {
			t.Errorf("%s: %d model calls over the limit", verb, n)
		}
	}
	if _, page := w.Get(t, person, "/ui/tasks/"+retried); !strings.Contains(page, "has reached its spending limit") {
		t.Error("the task's page does not say why it waits")
	}
	answer := func(id, choice string) {
		call(t, w, http.MethodPost, path+id+"/messages/"+openQuestion(t, w, id)+"/answer", map[string]any{"choice": choice}, nil)
	}
	answer(approved, "abandon")
	w.WaitTask(t, approved, "CANCELLED")
	file := filepath.Join(w.Configs, "projects", "till.yaml")
	if err := os.WriteFile(file, []byte(capped("till", "  daily_hard_usd: 50\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	call(t, w, http.MethodPost, "/api/v1/config/reload", nil, nil)
	answer(retried, "resume")
	w.WaitTask(t, retried, "COMPLETED")
}

// A person can give a task more money where the question is shown. The task
// page, the Inbox and vornikctl offered "Increase budget & resume" and had no
// place for the amount; and an amount that was not higher closed the question
// while the task went on waiting. Found 2026-12-26.
func TestMoreMoneyForATask(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Files: map[string]string{
		"projects/till.yaml":     capped("till", "  default_task_budget_usd: 0.35\n"),
		"workflows/e2e-steps.md": steps(false),
	}})
	w.Model.Usage.Prompt, w.Model.Usage.Completion = 200000, 1 // $0.40 a call
	person := w.SignIn(t, testbed.Administrator)
	id, status, body := ask(t, w, "till", "e2e-steps", "fence")
	if status >= 300 {
		t.Fatalf("create: HTTP %d: %s", status, body)
	}
	w.WaitTask(t, id, "AWAITING_INPUT")
	question := openQuestion(t, w, id)
	for _, page := range []string{"/ui/tasks/" + id, "/ui/inbox"} {
		if _, body := w.Get(t, person, page); !strings.Contains(body, `name="budget_usd"`) {
			t.Errorf("%s has no place for the amount", page)
		}
	}
	waits := func(after string) {
		if got, _ := w.TaskStatus(t, id); got != "AWAITING_INPUT" || openQuestion(t, w, id) != question {
			t.Fatalf("after %s the task is %s with the question %q, want %q still open", after, got, openQuestion(t, w, id), question)
		}
	}
	w.Post(t, person, "/ui/tasks/"+id+"/answer", url.Values{"checkpoint_id": {question}, "choice": {"increase"}, "budget_usd": {"0.2"}})
	waits("a lower amount in the console")
	status, body = w.Call(t, http.MethodPost, "/api/v1/projects/till/tasks/"+id+"/messages/"+question+"/answer",
		map[string]any{"choice": "increase", "metadata": map[string]any{"budget_usd": 0.2}}, nil)
	if status != http.StatusConflict || !strings.Contains(body, "$0.35") {
		t.Errorf("a lower amount in the API: HTTP %d: %s", status, body)
	}
	waits("a lower amount in the API")
	if out, err := exec.Command("go", "build", "-o", filepath.Join(w.Dir, "bin", "vornikctl"), "vornik.io/vornik/cmd/vornikctl").CombinedOutput(); err != nil {
		t.Fatalf("build vornikctl: %v\n%s", err, out)
	}
	ctl(t, w, "task", "answer", id, "--project", "till", "--checkpoint", question, "--choice", "increase", "--budget-usd", "9")
	w.WaitTask(t, id, "COMPLETED")
}

// The record of an approval names who decided, and a click that changed
// nothing leaves none: a task that had run read "task rejected by operator",
// a cancelled one "task approved by operator" twice, and nobody was named.
// Found 2026-12-26.
func TestTheRecordOfAnApproval(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{})
	person := w.SignIn(t, testbed.Administrator)
	records := func(id string) (all []string) {
		t.Helper()
		rows, err := w.DB(t).Query("SELECT content || ' (' || CASE WHEN COALESCE(author_id, '') = '' THEN 'nobody' ELSE 'named' END || ')' FROM task_messages WHERE task_id = ? AND content LIKE 'task %' ORDER BY created_at", id)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			all = append(all, s)
		}
		return all
	}
	console := func(id, verb string) { w.Post(t, person, "/ui/tasks/"+id+"/"+verb, url.Values{}) }
	rest := func(id, verb string) {
		w.Call(t, http.MethodPost, "/api/v1/projects/"+testbed.Shop+"/tasks/"+id+"/"+verb, map[string]any{}, nil)
	}
	for name, c := range map[string]struct {
		first, then func(id, verb string)
		verb, late  string
		end, want   string
	}{
		"console": {console, rest, "approve", "reject", "COMPLETED", "task approved by operator (named)"},
		"api":     {rest, console, "reject", "approve", "CANCELLED", "task rejected by operator (named)"},
	} {
		id, status, body := ask(t, w, testbed.Shop, "", name)
		if status >= 300 {
			t.Fatalf("create: HTTP %d: %s", status, body)
		}
		w.WaitTask(t, id, "COMPLETED")
		putBack(t, w, id, "AWAITING_APPROVAL")
		c.first(id, c.verb)
		w.WaitTask(t, id, c.end)
		for _, late := range []func(id, verb string){console, c.then} {
			late(id, c.late)
			late(id, c.verb)
		}
		if got := strings.Join(records(id), "; "); got != c.want {
			t.Errorf("%s: the records are %q, want %q", name, got, c.want)
		}
	}
}
