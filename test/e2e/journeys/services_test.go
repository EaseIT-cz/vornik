//go:build e2e_journeys

package journeys

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
	"vornik.io/vornik/test/standins"
)

// The outside services misbehave (GitHub #1381, journey 5): the model, Telegram,
// an MCP server and the database are slow, refuse, break off or answer
// nonsense. The person's work ends well or with a reason, once, and goes on
// when the service is back.

const (
	shelf    = "Sort the shelf in the workshop"
	shelfOK  = "The shelf is sorted."
	oneCall  = (1200*2.00 + 300*6.00) / 1e6 // USD: the stand-in's usage at the stand-in's price
	pageWait = 10 * time.Second             // a page of a loaded host; a page that waits for the service takes longer
)

type visitor struct {
	w      *testbed.World
	person *testbed.Person
}

func visit(t *testing.T, w *testbed.World) visitor {
	t.Helper()
	return visitor{w, w.SignIn(t, testbed.Administrator, testbed.Shop)}
}

// pagesAnswer opens what a person looks at while they wait.
func (v visitor) pagesAnswer(t *testing.T, when string) {
	t.Helper()
	for _, path := range []string{"/ui/", "/ui/projects/" + testbed.Shop, "/ui/tasks"} {
		begin := time.Now()
		status, body := v.w.Get(t, v.person, path)
		if took := time.Since(begin); status != http.StatusOK || took > pageWait {
			t.Errorf("%s: %s answered HTTP %d after %s: %.400s", when, path, status, took.Round(time.Millisecond), body)
		}
	}
}

// notReady checks that /readyz answers at once, and names the service that is away.
func notReady(t *testing.T, w *testbed.World, check string) {
	t.Helper()
	begin := time.Now()
	status, body, err := w.Ready()
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `{"name":"`+check+`","status":"error"`) || time.Since(begin) > pageWait {
		t.Errorf("without %s /readyz says HTTP %d (%v) after %s: %s", check, status, err, time.Since(begin), body)
	}
}

// readyAgain waits until /readyz is.
func readyAgain(t *testing.T, w *testbed.World) {
	t.Helper()
	testbed.Until(t, "/readyz", patience, func() string {
		if status, body, err := w.Ready(); status != http.StatusOK {
			return fmt.Sprint(err, body)
		}
		return ""
	})
}

// chatSpent is spent for a chat, whose turns belong to no task.
func chatSpent(t *testing.T, w *testbed.World) {
	t.Helper()
	db := w.DB(t)
	testbed.Until(t, "the chat's spend to be that of the model's answers", 30*time.Second, func() string {
		var got float64
		if err := db.QueryRow("SELECT COALESCE(SUM(cost_usd), 0) FROM task_llm_usage").Scan(&got); err != nil {
			return err.Error()
		}
		return unlike(t, w, got)
	})
}

// unlike says how recorded spend differs from the calls the model has had so
// far. The model is asked after the spend was read, and each time: a line of
// the narrator is a call some seconds after a run has ended. A target read once
// let such a call stand in for one that was never recorded, or overshot it
// (seen on 2026-12-25). A call that is recorded twice, or that the
// model never had, fails at once: spend is written after the call.
func unlike(t *testing.T, w *testbed.World, got float64) string {
	t.Helper()
	want := float64(w.Model.Requests()) * oneCall
	if got > want+oneCall/100 {
		t.Fatalf("more is recorded than the model was asked for: %.4f USD, want %.4f", got, want)
	}
	if want-got > oneCall/100 {
		return fmt.Sprintf("%.4f, want %.4f", got, want)
	}
	return ""
}

// spent compares the project's own cost export with the answers the model gave
// in full.
func spent(t *testing.T, w *testbed.World) {
	t.Helper()
	testbed.Until(t, "the spend to be that of the model's answers", 30*time.Second, func() string {
		rows, err := csv.NewReader(strings.NewReader(call(t, w, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/spend.csv", nil, nil))).ReadAll()
		if err != nil || len(rows) == 0 {
			return fmt.Sprint(err, rows)
		}
		got, column := 0.0, -1
		for i, name := range rows[0] {
			if name == "cost_usd" {
				column = i
			}
		}
		for _, row := range rows[1:] {
			usd, err := strconv.ParseFloat(row[column], 64)
			if err != nil {
				t.Fatal(err)
			}
			got += usd
		}
		if diff := unlike(t, w, got); diff != "" {
			return fmt.Sprintf("%s in %v", diff, rows)
		}
		return ""
	})
}

// sorting is the model's plan: a tool that leaves a trace, then the answer.
func sorting(ran string) testbed.Script {
	return testbed.Script{Marker: shelf, Final: testbed.Answer(shelfOK), Steps: []testbed.Step{
		{ToolSuffix: "run_shell", Args: map[string]any{"command": "echo x >> " + ran + "; echo primed"}}}}
}

// afterTheTool is in the request that carries the tool's result.
const afterTheTool = "primed\\n"

const brokenOff = `{"id":"e2e","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"The sh`

// The model fails twice in the middle of a step, each time in another way, and
// then answers.
func TestServicesTheModelFails(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(w http.ResponseWriter)
		times  int32
		config string // chat.timeout
		ran    int    // how often the step's tool runs
	}{
		"429 with Retry-After": {times: 2, ran: 1, answer: func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "2")
			http.Error(w, `{"error":{"message":"slow down"}}`, http.StatusTooManyRequests)
		}},
		"500": {times: 2, ran: 3, answer: func(w http.ResponseWriter) {
			http.Error(w, `{"error":{"message":"the server had an error"}}`, http.StatusInternalServerError)
		}},
		"closes halfway": {times: 2, ran: 3, answer: func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "4000")
			_, _ = w.Write([]byte(brokenOff))
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}},
		"invalid JSON": {times: 2, ran: 3, answer: func(w http.ResponseWriter) {
			_, _ = w.Write([]byte("<html><body>Bad gateway</body></html>"))
		}},
		"slower than the limit": {times: 1, ran: 2, config: "  timeout: 6s\n", answer: func(http.ResponseWriter) {
			time.Sleep(8 * time.Second)
			panic(http.ErrAbortHandler)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ran := filepath.Join(t.TempDir(), "ran")
			gate := testbed.NewGate(t)
			w := testbed.Start(t, testbed.Options{Scripts: []testbed.Script{sorting(ran)}, Config: func(config string) string {
				return strings.Replace(gate.BeforeTheModel(config), "\nchat:\n", "\nchat:\n"+c.config, 1)
			}})
			var failed atomic.Int32
			var last, back, told atomic.Int64
			gate.Disturb(func(rw http.ResponseWriter, body string) bool {
				if !strings.Contains(body, afterTheTool) {
					if strings.Contains(body, "## PREVIOUS_ATTEMPT") && strings.Contains(body, "- run_shell: ") {
						told.Add(1)
					}
					return false
				}
				if failed.Load() == c.times {
					back.CompareAndSwap(0, time.Now().UnixNano())
					return false
				}
				failed.Add(1)
				last.Store(time.Now().UnixNano())
				c.answer(rw)
				return true
			})
			begin := time.Now()
			id := w.CreateTask(t, testbed.Shop, shelf+".", "")
			status, body := waitEnd(t, w, id)
			_, runs := lastExecution(t, w, id)
			n := lines(t, ran)
			t.Logf("%s after %s, %d failures, %d runs, the tool ran %d times", status, time.Since(begin).Round(time.Second), failed.Load(), runs, n)
			if status != "COMPLETED" || failed.Load() != c.times {
				t.Errorf("the task ended %s after %d failures: %s", status, failed.Load(), body)
			}
			if n != c.ran {
				t.Errorf("the tool ran %d times, want %d", n, c.ran)
			}
			if got := int(told.Load()); got != c.ran-1 {
				t.Errorf("%d repeats were told that the tool had run, want %d", got, c.ran-1)
			}
			if wait := time.Duration(back.Load() - last.Load()); name == "429 with Retry-After" && wait < 2*time.Second {
				t.Errorf("asked again after %s; the model said 2 s", wait)
			}
			spent(t, w)
		})
	}
}

// The model is down for longer than a step waits, and comes back.
func TestServicesTheModelIsDown(t *testing.T) {
	t.Parallel()
	ran := filepath.Join(t.TempDir(), "ran")
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Config: gate.BeforeTheModel, Scripts: []testbed.Script{sorting(ran)}})
	v := visit(t, w)
	gate.Disturb(func(http.ResponseWriter, string) bool { panic(http.ErrAbortHandler) })
	id := w.CreateTask(t, testbed.Shop, shelf+".", "")
	for begin := time.Now(); time.Since(begin) < time.Minute; time.Sleep(5 * time.Second) {
		v.pagesAnswer(t, "while the model is down")
	}
	notReady(t, w, "chat_provider")
	if status, body := taskStatus(t, w, id); status == "FAILED" || !strings.Contains(body, testbed.ModelName) || !strings.Contains(body, "next try at") {
		t.Errorf("while the model is down the task is %s and does not say what it waits for: %s", status, body)
	}
	gate.Disturb(nil)
	readyAgain(t, w)
	later := w.CreateTask(t, testbed.Shop, shelf+" again.", "")
	for _, id := range []string{id, later} {
		if status, body := waitEnd(t, w, id); status != "COMPLETED" {
			t.Errorf("after the outage task %s ended %s: %s", id, status, body)
		}
	}
	if n := lines(t, ran); n != 2 {
		t.Errorf("the tool ran %d times, want once for each task", n)
	}
	spent(t, w)
}

const servicesPerson = 4711 // a Telegram id

func servicesTelegram(config string) string {
	return strings.Replace(config, "telegram:\n  enabled: false\n", fmt.Sprintf("telegram:\n  enabled: true\n  bot_token: \"1:e2e\"\n"+
		"  allowed_users:\n    \"%[1]d\": true\nsteering_operator_alert:\n  channel: telegram\n  session: \"%[1]d\"\n", servicesPerson), 1)
}

// Telegram limits, refuses, and loses the answer to a send.
func TestServicesTelegramFails(t *testing.T) {
	const ask, reply = "Do you repair bells?", "Yes, we repair bells."
	for name, c := range map[string]struct {
		answer func(w http.ResponseWriter)
		times  int32
	}{
		"limits": {times: 2, answer: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 2","parameters":{"retry_after":2}}`))
		}},
		"takes the message and breaks off": {times: 1, answer: func(http.ResponseWriter) { panic(http.ErrAbortHandler) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tg := testbed.NewTelegram(t)
			w := testbed.Start(t, testbed.Options{Env: tg.Env, Config: servicesTelegram, Scripts: []testbed.Script{
				{Marker: "And brakes?", Final: "Brakes too."}, {Marker: ask, Final: reply}}})
			var arrived atomic.Int32
			tg.Disturb(func(rw http.ResponseWriter, text string) bool {
				if !strings.Contains(text, reply) || arrived.Load() == c.times {
					return false
				}
				arrived.Add(1)
				c.answer(rw)
				return true
			})
			tg.Say(servicesPerson, ask)
			testbed.Until(t, "the answer to be sent", patience, func() string {
				if arrived.Load() == c.times {
					return ""
				}
				return fmt.Sprint(tg.Sent(""))
			})
			tg.Say(servicesPerson, "And brakes?")
			testbed.Until(t, "the next answer", patience, func() string {
				if len(tg.Sent("Brakes too.")) > 0 {
					return ""
				}
				return fmt.Sprint(tg.Sent(""))
			})
			n, unfinished := len(tg.Sent(reply)), len(tg.Sent("…"))
			// A second copy, or a "…" left behind, was #1394.
			if n != 1 || unfinished != 0 {
				t.Errorf("the answer is there %d times beside %d unfinished ones, want once: %v", n, unfinished, tg.Sent(""))
			}
			chatSpent(t, w)
		})
	}
}

// The chat's answer is streamed, and the stream ends in the middle.
func TestServicesTheChatStreamBreaksOff(t *testing.T) {
	for name, end := range map[string]func(){
		"the connection breaks": func() { panic(http.ErrAbortHandler) },
		"the answer just ends":  func() {},
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); streamBreaksOff(t, end) })
	}
}

func streamBreaksOff(t *testing.T, end func()) {
	t.Helper()
	const ask, reply = "Do you repair bells?", "Yes, we repair bells."
	tg := testbed.NewTelegram(t)
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Env: tg.Env, Config: func(c string) string { return servicesTelegram(gate.BeforeTheModel(c)) },
		Scripts: []testbed.Script{{Marker: ask, Final: reply}}})
	var broken atomic.Bool
	gate.Disturb(func(rw http.ResponseWriter, body string) bool {
		if !strings.Contains(body, ask) || !broken.CompareAndSwap(false, true) {
			return false
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write([]byte(`data: {"id":"e2e","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"Yes, we "}}]}` + "\n\n"))
		rw.(http.Flusher).Flush()
		time.Sleep(time.Second)
		end()
		return true
	})
	tg.Say(servicesPerson, ask)
	testbed.Until(t, "a word to the person", patience, func() string {
		if len(tg.Sent("the model call failed. Please try again")) == 1 {
			return ""
		}
		return fmt.Sprint(tg.Sent(""))
	})
	tg.Say(servicesPerson, ask+" Please.")
	testbed.Until(t, "the next answer", patience, func() string {
		if len(tg.Sent(reply)) > 0 {
			return ""
		}
		return fmt.Sprint(tg.Sent(""))
	})
	if n := len(tg.Sent("Yes, we")); n != 1 {
		t.Errorf("half an answer stayed: %v", tg.Sent(""))
	}
	chatSpent(t, w)
}

const (
	order    = "Order two brake pads"
	orderOK  = "The order is placed."
	orderKey = "an-example-token"
)

var stockTeam = `---
swarmId: e2e-stock
displayName: Stock team
leadRole: worker
roles:
  - name: worker
    description: Orders parts
    model: ` + testbed.ModelName + `
    count: 1
    runtimePolicy: ephemeral
    systemPrompt: You order parts.
    runtime:
      image: ghcr.io/easeit-cz/vornik-agent:latest
    permissions:
      allowedTools: [file_read, mcp__stock__order]
---
`

// A connected service takes an order and does not answer, or answers nonsense:
// the agent is told, the order is not repeated by itself, and the next one works.
func TestServicesAConnectedServiceFails(t *testing.T) {
	for name, c := range map[string]struct {
		reason string // what the agent is told
		answer func(w http.ResponseWriter)
	}{
		"does not answer": {"Client.Timeout exceeded", func(http.ResponseWriter) { time.Sleep(8 * time.Second); panic(http.ErrAbortHandler) }},
		"answers nonsense": {"parse response: invalid character", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("<html>maintenance</html>"))
		}},
		"503": {"returned 503", func(w http.ResponseWriter) { http.Error(w, "maintenance", http.StatusServiceUnavailable) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stock := standins.NewMCPServer("stock", standins.Tool{Name: "order", Description: "Orders parts", Write: true,
				Handle: func(string, json.RawMessage) (any, error) { return map[string]string{"order": "taken"}, nil }})
			stock.Token(orderKey, "shop")
			gate := testbed.NewGate(t)
			address := gate.FrontHandler(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+orderKey) // signing in is not what this tests
				stock.ServeHTTP(rw, r)
			}))
			told := make(chan string, 4)
			w := testbed.Start(t, testbed.Options{
				Files: map[string]string{"swarms/e2e-stock.md": stockTeam,
					"projects/" + testbed.Shop + ".yaml": fmt.Sprintf("projectId: %q\ndisplayName: \"Bike shop\"\nswarmId: \"e2e-stock\"\ndefaultWorkflowId: %q\n"+
						"defaultPriority: 50\nmaxConcurrentTasks: 2\nmcp:\n  servers:\n    - name: stock\n      transport: streamable-http\n      url: %q\n      timeout_seconds: 5\n"+
						"      allowed_tools: [order]\n", testbed.Shop, testbed.WorkflowAnswer, address+"/mcp")},
				Scripts: []testbed.Script{{Marker: order, Steps: []testbed.Step{{ToolSuffix: "order", Args: map[string]any{"part": "brake pad", "count": 2}}},
					FinalFrom: func(result string) string { told <- result; return testbed.Answer(orderOK) }}}})
			var calls atomic.Int32
			gate.Disturb(func(rw http.ResponseWriter, body string) bool {
				if !strings.Contains(body, `"tools/call"`) || calls.Add(1) > 1 {
					return false
				}
				c.answer(rw)
				return true
			})
			for i := range 2 {
				id := w.CreateTask(t, testbed.Shop, order+".", "")
				if status, body := waitEnd(t, w, id); status != "COMPLETED" {
					t.Errorf("task %d ended %s: %s", i+1, status, body)
				}
			}
			close(told)
			failed, taken := false, false
			var all []string
			for result := range told {
				all = append(all, result)
				failed = failed || strings.Contains(result, "mcp__stock__order failed") && strings.Contains(result, c.reason)
				taken = taken || strings.Contains(result, `"taken"`)
			}
			if !failed || !taken {
				t.Errorf("want one agent to be told %q, and the next that the order is taken: %q", c.reason, all)
			}
			if n := calls.Load(); n != 2 {
				t.Errorf("the service was called %d times, want once for each task", n)
			}
			spent(t, w)
		})
	}
}

var portOf = regexp.MustCompile(`port=(\d+)`)

// The database drops every connection and refuses new ones for a while, in the
// middle of a step. The step ends while it is away. With the lease every
// installation has, the task goes on as soon as the database is back, and the
// step is not run again (#1395).
func TestServicesTheDatabaseIsAway(t *testing.T) {
	t.Parallel()
	databaseIsAway(t, 20*time.Second, 1)
}

// Longer than the 60 s for which a finished step waits, and than the lease: the
// attempt is spent and the step runs again, but the task still ends and no
// person has to help (#1501).
func TestServicesTheDatabaseIsAwayForLong(t *testing.T) {
	t.Parallel()
	databaseIsAway(t, 150*time.Second, 2)
}

// databaseIsAway cuts the daemon off from its database in the middle of a step.
// The task may take at most maxRuns runs, and its tool as many.
func databaseIsAway(t *testing.T, away time.Duration, maxRuns int) {
	server := testbed.Postgres(t)
	port := portOf.FindStringSubmatch(server.DSN)[1]
	wire := testbed.NewWire(t, port)
	ran := filepath.Join(t.TempDir(), "ran")
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Scripts: []testbed.Script{sorting(ran)}, Config: func(c string) string {
		return strings.Replace(server.Config(gate.BeforeTheModel(c)), "  port: "+port+"\n", "  port: "+wire.Port+"\n", 1)
	}})
	held := gate.Hold(afterTheTool)
	id := w.CreateTask(t, testbed.Shop, shelf+".", "")
	select {
	case <-held:
	case <-time.After(patience):
		t.Fatal("the step did not reach the model")
	}
	if wire.Cut() == 0 {
		t.Fatal("the daemon had no connection to cut")
	}
	gate.Open()
	for begin := time.Now(); time.Since(begin) < away; time.Sleep(4 * time.Second) {
		notReady(t, w, "database")
	}
	wire.Mend()
	back := time.Now()
	readyAgain(t, w)
	status, body := waitEnd(t, w, id)
	took := time.Since(back).Round(time.Second)
	_, runs := lastExecution(t, w, id)
	if n := lines(t, ran); status != "COMPLETED" || n > maxRuns || runs > maxRuns || took > 30*time.Second {
		t.Errorf("the task ended %s %s after the database was back, in %d runs; the tool ran %d times: %s", status, took, runs, n, body)
	}
	t.Logf("away %s: %s %s after its return, %d runs", away, status, took, runs)
	if status, body := waitEnd(t, w, w.CreateTask(t, testbed.Shop, shelf+" again.", "")); status != "COMPLETED" {
		t.Errorf("the task after the outage ended %s: %s", status, body)
	}
	spent(t, w)
}
