//go:build e2e_journeys

package journeys

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// These tests kill the daemon with SIGKILL at a moment a stand-in fixes: it
// has the request and keeps its answer. Then the daemon starts on the same
// data, and the stand-ins say what arrived how often.

// quickLease makes the scheduler notice an abandoned task sooner. The agents'
// own 90 seconds of grace stay.
func quickLease(config string) string {
	return strings.Replace(config, "lease_timeout: 5m", "lease_timeout: 30s", 1)
}

const recovery = 6 * time.Minute // lease, grace and retry, with room for a loaded host

// arrived waits for a held request.
func arrived(t *testing.T, held <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-held:
	case <-time.After(patience):
		t.Fatalf("%s did not arrive in %s", what, patience)
	}
}

func lines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// waitEnd waits until a task has ended and returns how.
func waitEnd(t *testing.T, w *testbed.World, id string) (status, body string) {
	t.Helper()
	testbed.Until(t, "task "+id+" to end", recovery, func() string {
		status, body = taskStatus(t, w, id)
		if status == "COMPLETED" || status == "FAILED" {
			return ""
		}
		return body[:min(len(body), 1500)]
	})
	return status, body
}

const paint = "Paint the fence behind the shop"

// The agent works on a tool while the daemon is dead: the new daemon takes
// the running agent over, and nothing runs twice.
func TestKilledWhileAToolRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	done, started, goOn := filepath.Join(dir, "done"), filepath.Join(dir, "started"), filepath.Join(dir, "go")
	w := testbed.Start(t, testbed.Options{Config: quickLease, Scripts: []testbed.Script{{Marker: paint, Steps: []testbed.Step{
		{ToolSuffix: "run_shell", Args: map[string]any{"command": fmt.Sprintf(
			"echo x >> %s; for i in $(seq 600); do [ -e %s ] && break; sleep 0.1; done; echo x >> %s", started, goOn, done)}}},
		Final: testbed.Answer("The fence is blue.")}}})
	id := w.CreateTask(t, testbed.Shop, paint+".", "")
	testbed.Until(t, "the tool to start", patience, func() string {
		if lines(t, started) == 1 {
			return ""
		}
		return "nothing"
	})
	w.Kill()
	w.StartAgain(t)
	if err := os.WriteFile(goOn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if status, body := waitEnd(t, w, id); status != "COMPLETED" {
		t.Errorf("the task ended %s: %s", status, body)
	}
	if s, d := lines(t, started), lines(t, done); s != 1 || d != 1 {
		t.Errorf("the tool started %d times and ended %d times, want once", s, d)
	}
	if _, runs := lastExecution(t, w, id); runs != 1 {
		t.Errorf("%d runs, want 1", runs)
	}
}

// The agent waits for the model, whose answer passes through the daemon, so
// the step cannot go on. It is repeated, and the repeat is told what the
// first attempt did (executor design §6.2).
func TestKilledWhileTheModelAnswers(t *testing.T) {
	t.Parallel()
	killedAtTheModel(t, func(*testbed.World) {})
}

// The same with the agents gone too, as after a power cut.
func TestPowerCutDuringAStep(t *testing.T) {
	t.Parallel()
	killedAtTheModel(t, func(w *testbed.World) { w.PodmanKillAll(t) })
}

func killedAtTheModel(t *testing.T, meanwhile func(*testbed.World)) {
	t.Helper()
	started := filepath.Join(t.TempDir(), "started")
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Config: func(c string) string { return gate.BeforeTheModel(quickLease(c)) },
		Scripts: []testbed.Script{{Marker: paint, Steps: []testbed.Step{
			{ToolSuffix: "run_shell", Args: map[string]any{"command": "echo x >> " + started + "; echo primed"}}},
			Final: testbed.Answer("The fence is blue.")}}})
	held := gate.Hold("primed\\n") // the tool's result, on its way to the model
	id := w.CreateTask(t, testbed.Shop, paint+".", "")
	arrived(t, held, "the request with the tool's result")
	w.Kill()
	meanwhile(w)
	gate.Open()
	w.StartAgain(t)
	begin := time.Now()
	if status, body := waitEnd(t, w, id); status != "COMPLETED" {
		t.Errorf("the task ended %s: %s", status, body)
	}
	_, runs := lastExecution(t, w, id)
	n := lines(t, started)
	t.Logf("ended %s after the start; %d runs, the tool ran %d times", time.Since(begin).Round(time.Second), runs, n)
	if n != 2 {
		t.Errorf("the tool ran %d times, want the interrupted time and one more", n)
	}
	told := false
	for _, prompt := range w.Model.FirstTurns() {
		told = told || strings.Contains(prompt, paint) && strings.Contains(prompt, "PREVIOUS_ATTEMPT") && strings.Contains(prompt, "run_shell")
	}
	if !told {
		t.Error("the repeated step was not told that the tool had run before")
	}
}

// An approval that waits is still there, and can be given once.
func TestKilledWhileAnApprovalWaits(t *testing.T) {
	t.Parallel()
	ran := filepath.Join(t.TempDir(), "ran")
	w := testbed.Start(t, testbed.Options{Config: quickLease, Scripts: []testbed.Script{{Marker: paint, Steps: []testbed.Step{
		{ToolSuffix: "run_shell", Args: map[string]any{"command": "echo x >> " + ran}}}, Final: testbed.Answer("The fence is blue.")}}})
	id := w.CreateTask(t, testbed.Shop, paint+".", testbed.WorkflowRelease)
	waitApproval(t, w, id)
	w.Kill()
	w.StartAgain(t)
	// Another task from start to end shows that the scheduler has passed the waiting one.
	waitTask(t, w, w.CreateTask(t, testbed.Shop, "Say hello.", ""), "COMPLETED")
	waitApproval(t, w, id)
	if n := lines(t, ran); n != 0 {
		t.Fatalf("the step behind the approval ran %d times without it", n)
	}
	approve(t, w, id)
	waitTask(t, w, id, "COMPLETED")
	if n := lines(t, ran); n != 1 {
		t.Errorf("the approved step ran %d times, want once", n)
	}
}

const charter = "Keep the fence behind the shop in good order"

func missionTasks(t *testing.T, w *testbed.World) int {
	t.Helper()
	var n int
	if err := w.DB(t).QueryRow("SELECT count(*) FROM tasks WHERE mission_id IS NOT NULL").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mission(t *testing.T, telegram *testbed.Telegram) (*testbed.World, *testbed.Gate, string) {
	t.Helper()
	ran := filepath.Join(t.TempDir(), "ran")
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Env: telegram.Env,
		Config: func(c string) string { return withTelegram(gate.BeforeTheModel(quickLease(c))) },
		Scripts: []testbed.Script{
			{Marker: charter, Steps: []testbed.Step{
				{ToolSuffix: "create_task", Args: map[string]any{"type": "paint", "prompt": paint + "."}},
				{ToolSuffix: "mission_ask", Args: map[string]any{"question": question, "answers": []string{"Blue", "Red"}}},
				{ToolSuffix: "mission_wait", Args: map[string]any{"until": time.Now().Add(20 * time.Hour).UTC().Format(time.RFC3339), "reason": "the paint dries"}},
			}, Final: "The mission goes on."},
			{Marker: paint, Steps: []testbed.Step{{ToolSuffix: "run_shell", Args: map[string]any{"command": "echo x >> " + ran}}},
				Final: testbed.Answer("The fence is blue.")},
		}})
	return w, gate, ran
}

const question = "Which colour shall the gate beside the fence have?"

// taskEnds waits until the mission's task is done. A kill before that cuts the
// step, which then runs again by design (TestPowerCutDuringAStep); on a busy
// host the mission asks its question while its task still works.
func taskEnds(t *testing.T, w *testbed.World, id string) {
	t.Helper()
	testbed.Until(t, "the mission's task to end", recovery, func() string {
		var open int
		if err := w.DB(t).QueryRow("SELECT count(*) FROM tasks WHERE mission_id = ? AND status <> 'COMPLETED'", id).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if open == 0 {
			return ""
		}
		return fmt.Sprintf("%d open", open)
	})
}

// goesOn finishes the mission's work after a restart and counts it.
func goesOn(t *testing.T, w *testbed.World, tg *testbed.Telegram, id, ran string) {
	t.Helper()
	testbed.Until(t, "the mission to ask", recovery, func() string {
		var m testbed.Mission
		body := call(t, w, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/missions/"+id, nil, &m)
		if m.Status == "WAITING_OPERATOR" && !m.Running {
			return ""
		}
		return body[:min(len(body), 800)]
	})
	// The question is stored with the status and marked when it was sent.
	testbed.Until(t, "the question to be marked as sent", recovery, func() string {
		var sent int
		if err := w.DB(t).QueryRow("SELECT count(*) FROM missions WHERE id = ? AND notice <> '' AND notice_sent_at IS NOT NULL", id).Scan(&sent); err != nil {
			t.Fatal(err)
		}
		if sent == 1 {
			return ""
		}
		return fmt.Sprintf("%d messages so far", len(tg.Sent(question)))
	})
	taskEnds(t, w, id)
	if n := missionTasks(t, w); n != 1 {
		t.Errorf("the mission has %d tasks, want 1", n)
	}
	if n := lines(t, ran); n != 1 {
		t.Errorf("its work ran %d times, want once", n)
	}
	call(t, w, http.MethodPost, "/api/v1/projects/"+testbed.Shop+"/missions/"+id+"/say", map[string]any{"text": "Blue"}, nil)
	w.WaitMission(t, testbed.Shop, id, func(m testbed.Mission) bool { return m.Status == "ACTIVE" && !m.Running })
}

// Killed before the first answer of a turn, and between a turn's task and its
// next answer: the turn goes on, with one task and one question.
func TestKilledInTheMiddleOfAMissionTurn(t *testing.T) {
	for name, at := range map[string]string{"before the first answer": charter, "after the task was created": `"tool_call_id"`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tg := testbed.NewTelegram(t)
			w, gate, ran := mission(t, tg)
			held := gate.Hold(at)
			id := w.StartMission(t, testbed.Shop, charter+".")
			arrived(t, held, "the turn's request")
			w.Kill()
			gate.Open()
			w.StartAgain(t)
			goesOn(t, w, tg, id, ran)
			if n := len(tg.Sent(question)); n != 1 {
				t.Errorf("the question was sent %d times, want once", n)
			}
		})
	}
}

// Killed between two turns: nothing is repeated, and the answer wakes it.
func TestKilledBetweenTwoMissionTurns(t *testing.T) {
	t.Parallel()
	tg := testbed.NewTelegram(t)
	w, gate, ran := mission(t, tg)
	id := w.StartMission(t, testbed.Shop, charter+".")
	m := w.WaitMission(t, testbed.Shop, id, func(m testbed.Mission) bool { return m.Status == "WAITING_OPERATOR" && !m.Running })
	testbed.Until(t, "the question", patience, func() string {
		var sent int
		_ = w.DB(t).QueryRow("SELECT count(*) FROM missions WHERE notice_sent_at IS NOT NULL").Scan(&sent)
		if sent == 1 {
			return ""
		}
		return "not marked as sent"
	})
	taskEnds(t, w, id)
	asked := gate.Count(charter)
	w.Kill()
	w.StartAgain(t)
	goesOnAt := w.WaitMission(t, testbed.Shop, id, func(testbed.Mission) bool { return true })
	if goesOnAt.Turn != m.Turn || goesOnAt.Status != m.Status {
		t.Errorf("the mission is %+v after the start, was %+v", goesOnAt, m)
	}
	goesOn(t, w, tg, id, ran)
	if n := len(tg.Sent(question)); n != 1 {
		t.Errorf("the question was sent %d times, want once", n)
	}
	t.Logf("%d requests of the mission before the kill, %d after", asked, gate.Count(charter)-asked)
}

// Killed while its question is on the way: the design allows it to be sent
// twice and never lost (missions design 10.8).
func TestKilledWhileAMissionQuestionGoesOut(t *testing.T) {
	t.Parallel()
	tg := testbed.NewTelegram(t)
	w, _, ran := mission(t, tg)
	held := tg.Hold(question)
	id := w.StartMission(t, testbed.Shop, charter+".")
	arrived(t, held, "the question")
	taskEnds(t, w, id)
	w.Kill()
	tg.Release()
	w.StartAgain(t)
	goesOn(t, w, tg, id, ran)
	if n := len(tg.Sent(question)); n != 2 {
		t.Errorf("the question was sent %d times; want the interrupted one and one more", n)
	}
}

// Killed while a person's chat message is answered.
func TestKilledWhileAChatMessageIsAnswered(t *testing.T) {
	t.Parallel()
	const ask, reply = "When do you open tomorrow?", "We open at nine."
	const thanks, welcome = "Thank you for that", "You are welcome."
	tg := testbed.NewTelegram(t)
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Env: tg.Env, Config: func(c string) string { return withTelegram(gate.BeforeTheModel(c)) },
		Scripts: []testbed.Script{{Marker: thanks, Final: welcome}, {Marker: ask, Final: reply}}})
	held := gate.Hold(ask)
	tg.Say(person, ask)
	arrived(t, held, "the chat's request")
	w.Kill()
	gate.Open()
	w.StartAgain(t)
	testbed.Until(t, "an answer", patience, func() string {
		if len(tg.Sent(reply)) > 0 {
			return ""
		}
		return fmt.Sprint(tg.Sent(""))
	})
	tg.Say(person, thanks+".")
	testbed.Until(t, "the next message to be answered", patience, func() string {
		if len(tg.Sent(welcome)) > 0 {
			return ""
		}
		return fmt.Sprint(tg.Sent(""))
	})
	if n := len(tg.Sent(reply)); n != 1 {
		t.Errorf("the answer was sent %d times, want once: %v", n, tg.Sent(""))
	}
}

// Killed while it tells a chat that its task ended: the chat hears it after the
// start, once. Found by reading the code, 2026-12-26 (GitHub #1514): the row
// that names the chat stayed, and nothing read it again.
func TestKilledWhileATaskEndGoesOut(t *testing.T) {
	t.Parallel()
	const ask, order = "Please have the gate painted", "Paint the gate"
	tg := testbed.NewTelegram(t)
	w := testbed.Start(t, testbed.Options{Env: tg.Env, Config: withTelegram, Scripts: []testbed.Script{
		{Marker: ask, Final: "I have asked for it.", Steps: []testbed.Step{
			{ToolSuffix: "create_task", Args: map[string]any{"project_id": testbed.Shop, "type": "paint", "prompt": order + "."}}}},
		{Marker: order, Final: testbed.Answer("The gate is green.")},
	}})
	const ended = "✅ Task "
	held := tg.Hold(ended)
	tg.Say(person, ask+".")
	arrived(t, held, "the notice that the task ended")
	first := tg.Sent(ended)[0].Text // names the task: Telegram may send the chat's message again, for a second one
	w.Kill()
	tg.Release()
	w.StartAgain(t)
	testbed.Until(t, "the notice after the start", patience, func() string {
		if len(tg.Sent(first)) > 1 {
			return ""
		}
		return fmt.Sprint(tg.Sent(""))
	})
	w.Kill()
	w.StartAgain(t)
	time.Sleep(5 * time.Second)
	if n := len(tg.Sent(first)); n != 2 {
		t.Errorf("the end was told %d times; want the interrupted notice and one more", n)
	}
}

// Killed while a reminder is on the way: it is not sent again, and the doctor
// says that it may be missing (reminders design §12). Reminders need Postgres.
func TestKilledWhileAReminderGoesOut(t *testing.T) {
	t.Parallel()
	server := testbed.Postgres(t)
	tg := testbed.NewTelegram(t)
	w := testbed.Start(t, testbed.Options{Env: append(tg.Env, "VORNIK_REMINDERS_FIRING_GRACE=5s"),
		Config: func(c string) string { return server.Config(withTelegram(c)) }})
	held := tg.Hold(reminderDue)
	remind(t, w, reminderDue, time.Now().Add(20*time.Second))
	arrived(t, held, "the reminder")
	w.Kill()
	tg.Release()
	w.StartAgain(t)
	testbed.Until(t, "the reminder to be given up", 9*time.Minute, func() string { // the sweep runs every 5 minutes
		var list struct {
			Entries []struct{ Content, Status string }
		}
		body := call(t, w, http.MethodGet, "/api/v1/reminders", nil, &list)
		for _, r := range list.Entries {
			if r.Content == reminderDue && r.Status == "expired" {
				return ""
			}
		}
		return body
	})
	if n := len(tg.Sent(reminderDue)); n != 1 {
		t.Errorf("the reminder was sent %d times, want once", n)
	}
	if status, body := w.Call(t, http.MethodPost, "/api/v1/doctor", nil, nil); !strings.Contains(body, "; 1 undelivered.") {
		t.Errorf("the doctor does not name the reminder: HTTP %d, %.3000s", status, body)
	}
}

const (
	mix   = "Mix the paint for the fence"
	apply = "Put the paint on the fence"
)

// steps is a workflow of two agent steps, with an approval between them on demand.
func steps(approval bool) string {
	next, between := "work", ""
	if approval {
		next, between = "approve", "  approve:\n    type: approval\n    on_success: work\n    on_fail: failed\n"
	}
	agent := "    type: agent\n    role: worker\n    on_fail: failed\n    timeout: 5m\n"
	return "---\nworkflowId: e2e-steps\ndisplayName: Two steps\ndescription: Two steps\nversion: \"1.0\"\nentrypoint: first\n" +
		"maxStepVisits: 2\nmaxIterations: 6\nsteps:\n  first:\n" + agent + "    on_success: " + next + "\n" + between +
		"  work:\n" + agent + "    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n  failed:\n    status: FAILED\n---\n\n" +
		"## Prompts\n\n### first\n\n" + mix + ".\n\n### work\n\n" + apply + ".\n"
}

// What the first step left in the project's folder is there for the second
// step and in the project at the end, whatever interrupts the task between
// them. Found by TestKilledWhileAToolRuns (#1384): every run that went on
// after an interruption began in a new, empty copy of the project.
func TestWorkOfEarlierStepsSurvives(t *testing.T) {
	for name, c := range map[string]struct {
		approval  bool
		interrupt func(*testbed.World) // while the second step runs
		runs      int                  // how often the second step's tool starts
	}{
		"nothing happens":         {runs: 1},
		"an approval between":     {approval: true, runs: 1},
		"the daemon is killed":    {interrupt: (*testbed.World).Kill, runs: 1},
		"the daemon is restarted": {interrupt: (*testbed.World).Stop, runs: 2}, // a stop ends the agent
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			seen, started, goOn := filepath.Join(dir, "seen"), filepath.Join(dir, "started"), filepath.Join(dir, "go")
			shell := func(command string) []testbed.Step {
				return []testbed.Step{{ToolSuffix: "run_shell", Args: map[string]any{"command": command}}}
			}
			w := testbed.Start(t, testbed.Options{Config: quickLease, Files: map[string]string{"workflows/e2e-steps.md": steps(c.approval)},
				Scripts: []testbed.Script{
					{Marker: apply, Final: testbed.Answer("The fence is blue."), Steps: shell(fmt.Sprintf(
						"cat project/colour.txt >> %s || echo nothing >> %s; echo x >> %s; for i in $(seq 600); do [ -e %s ] && break; sleep 0.1; done; echo dry > project/fence.txt",
						seen, seen, started, goOn))},
					{Marker: mix, Final: testbed.Answer("The paint is mixed."), Steps: shell("echo blue > project/colour.txt")},
				}})
			w.ProjectInPlace(t)
			id := w.CreateTask(t, testbed.Shop, "Make the fence nice.", "e2e-steps")
			if c.approval {
				waitApproval(t, w, id)
				approve(t, w, id)
			}
			testbed.Until(t, "the second step's tool to start", patience, func() string {
				if lines(t, started) > 0 {
					return ""
				}
				_, body := taskStatus(t, w, id)
				return body[:min(len(body), 1000)]
			})
			if c.interrupt != nil {
				c.interrupt(w)
				w.StartAgain(t)
			}
			if err := os.WriteFile(goOn, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if status, body := waitEnd(t, w, id); status != "COMPLETED" {
				t.Errorf("the task ended %s: %s", status, body)
			}
			if n := lines(t, started); n != c.runs {
				t.Errorf("the second step's tool started %d times, want %d", n, c.runs)
			}
			if _, runs := lastExecution(t, w, id); runs != 1 {
				t.Errorf("%d runs, want 1", runs)
			}
			b, _ := os.ReadFile(seen)
			if want := strings.Repeat("blue\n", c.runs); string(b) != want {
				t.Errorf("the second step found %q, want %q", b, want)
			}
			for file, want := range map[string]string{"colour.txt": "blue\n", "fence.txt": "dry\n"} {
				b, err := os.ReadFile(filepath.Join(w.Dir, "workspaces", testbed.Shop, file))
				if err != nil || string(b) != want {
					t.Errorf("the project's %s is %q (%v), want %q", file, b, err, want)
				}
			}
		})
	}
}
