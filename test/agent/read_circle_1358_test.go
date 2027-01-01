package agent_test

// A step that reads the same files in circles is told so, then brought to an
// answer (agent runtime contract §8.2d, GitHub #1358).
//
// Incident: task_20261225053025_97c6c11db47a918e, step weigh. 176 calls in 100
// iterations: three files read 26, 26 and 23 times with greps in between, each
// grep a little different. No detector saw it, the step ended at its iteration
// cap, its last turn had no tools, so its declared file was never written and
// the job started over.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const circleNote = "brought nothing new"

// circleTask is a step that may read, search, run commands and write, and that
// owes glob ("" for none).
func circleTask(glob, tools string) string {
	return `{"taskId":"t-circle","projectId":"p-circle","swarm":{"role":"researcher"},
	  "workflow":{"stepId":"weigh","executionId":"e-circle","requireOutputGlob":"` + glob + `"},
	  "config":{"permissions":{"allowedTools":[` + tools + `]},"responseFormat":"json_object"},
	  "context":{"prompt":"Weigh the change and write your findings."}}`
}

const (
	owedFile    = "artifacts/out/research.md" // what the scripted write turn writes
	circleTools = `"file_read","grep","run_shell","file_write","current_time"`
)

// circleFiles are the incident's three files, at their sizes.
func circleFiles() map[string]string {
	fill := func(name string, n int) string {
		line := "the text of " + name + "\n"
		return strings.Repeat(line, n/len(line)+1)[:n]
	}
	return map[string]string{
		"a.txt": fill("alpha", 4808), "b.txt": fill("beta", 7586), "c.txt": fill("gamma", 8180),
	}
}

func readCall(path string) call { return call{"file_read", map[string]any{"path": path}} }

// newGrep searches for another word each round, so its answer is always new.
func newGrep(round int) call {
	return call{"grep", map[string]any{"pattern": "word-" + roundTag(round), "path": "a.txt"}}
}

// incidentRound is a round of the incident: one of the three files, and a grep
// that differs from every grep before it.
func incidentRound(round int) []call {
	return []call{readCall([]string{"a.txt", "b.txt", "c.txt"}[round%3]), newGrep(round)}
}

func countNotes(f *fakeLLM) int {
	reqs, n := f.requests(), 0
	seen := map[string]bool{}
	for _, r := range reqs {
		for _, m := range r.msgs {
			id, _ := m["tool_call_id"].(string)
			body, _ := m["content"].(string)
			if m["role"] == "tool" && !seen[id] && strings.Contains(body, circleNote) {
				seen[id] = true
				n++
			}
		}
	}
	return n
}

func writeTurns(f *fakeLLM) int {
	n := 0
	for _, r := range f.requests() {
		if r.tools == 1 {
			n++
		}
	}
	return n
}

func owedFileWritten(run budgetRun) bool {
	_, err := os.Stat(filepath.Join(run.ws, owedFile))
	return err == nil
}

func TestReadingInCirclesIsEndedWithTheFileWritten_1358(t *testing.T) {
	t.Parallel()
	f := &fakeLLM{calls: incidentRound, files: circleFiles(), task: circleTask(owedFile, circleTools), finals: []string{budgetFinalJSON}}
	run := runBudgetEntrypoint(t, f, "VORNIK_MAX_TOOL_ITERATIONS=100")
	if !owedFileWritten(run) {
		t.Error("the declared output file was not written")
	}
	if run.result["status"] != "COMPLETED" || run.result["agentOutcome"] != "degenerate_loop" {
		t.Errorf("status %v, agentOutcome %v; want COMPLETED, degenerate_loop", run.result["status"], run.result["agentOutcome"])
	}
	if run.result["research"] == nil {
		t.Error("the final answer is not in the result")
	}
	// Rounds 1-3 are new, 4-6 free, so round 26 is the 20th repeat; then one
	// write turn and one answer.
	if got := len(f.requests()); got != 28 {
		t.Errorf("%d requests, want 28", got)
	}
	if got := countNotes(f); got != 16 { // the 5th repeat to the 20th
		t.Errorf("%d notes, want 16", got)
	}
}

// The incident's other half: at the iteration cap an owed file can be written.
func TestIterationCapLetsTheOwedFileBeWritten_1358(t *testing.T) {
	base := func() *fakeLLM {
		return &fakeLLM{
			toolCmd: func(n int) string { return fillCmd(n, 100) },
			task:    circleTask(owedFile, circleTools),
			finals:  []string{budgetFinalJSON},
		}
	}
	for name, tc := range map[string]struct {
		change  func(*fakeLLM)
		turns   int
		written bool
	}{
		"owed":              {func(*fakeLLM) {}, 1, true},
		"first turn prose":  {func(f *fakeLLM) { f.declines = 1 }, 2, true},
		"both turns prose":  {func(f *fakeLLM) { f.declines = 9 }, 2, false},
		"already written":   {func(f *fakeLLM) { f.files = map[string]string{owedFile: "done"} }, 0, true},
		"nothing declared":  {func(f *fakeLLM) { f.task = circleTask("", circleTools) }, 0, false},
		"no right to write": {func(f *fakeLLM) { f.task = circleTask(owedFile, `"run_shell"`) }, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := base()
			tc.change(f)
			run := runBudgetEntrypoint(t, f, "VORNIK_MAX_TOOL_ITERATIONS=5")
			if got := writeTurns(f); got != tc.turns {
				t.Errorf("%d write turns, want %d", got, tc.turns)
			}
			if got := len(f.requests()); got != 5+tc.turns+1 {
				t.Errorf("%d requests, want 5 rounds, %d write turns and an answer", got, tc.turns)
			}
			if got := owedFileWritten(run); got != tc.written {
				t.Errorf("file written: %v, want %v", got, tc.written)
			}
			if run.result["status"] != "COMPLETED" || run.result["agentOutcome"] != "iteration_exhausted" {
				t.Errorf("status %v, agentOutcome %v; want COMPLETED, iteration_exhausted", run.result["status"], run.result["agentOutcome"])
			}
		})
	}
}

// A step that circles and spends its prompt-token budget first keeps that
// budget's own ending: its write turn, its answer, its label.
func TestCircleUnderAPromptTokenBudget_1358(t *testing.T) {
	t.Parallel()
	f := &fakeLLM{calls: incidentRound, files: circleFiles(), task: circleTask(owedFile, circleTools), finals: []string{budgetFinalJSON}}
	run := runBudgetEntrypoint(t, f, "VORNIK_STEP_PROMPT_TOKEN_BUDGET=100000")
	if !owedFileWritten(run) || writeTurns(f) != 1 || run.result["research"] == nil {
		t.Errorf("file written %v, %d write turns, answer %v", owedFileWritten(run), writeTurns(f), run.result["research"])
	}
	if run.result["agentOutcome"] != "prompt_token_budget" {
		t.Errorf("agentOutcome %v, want prompt_token_budget", run.result["agentOutcome"])
	}
}

// Work that repeats a call for a reason is never counted: 40 rounds, no note,
// and the model itself ends the step.
func TestHonestRepetitionIsNotACircle_1358(t *testing.T) {
	abc := []string{"a.txt", "b.txt", "c.txt"}
	shell := func(cmd string) call { return call{"run_shell", map[string]any{"command": cmd}} }
	for name, round := range map[string]func(n int) []call{
		"edit, then read again": func(n int) []call {
			if n%4 == 0 {
				return []call{{"file_write", map[string]any{"path": "x.txt", "content": "same"}}}
			}
			return []call{readCall(abc[n%3])}
		},
		"poll until it changes": func(n int) []call {
			if n%2 == 0 {
				return []call{shell("true")}
			}
			return []call{shell("echo running")}
		},
		"a clock in between": func(n int) []call {
			return []call{readCall(abc[n%3]), {"current_time", map[string]any{}}, newGrep(n)}
		},
		"new searches only": func(n int) []call {
			return []call{newGrep(n)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &fakeLLM{calls: round, stopAfter: 40, files: circleFiles(), task: circleTask("", circleTools), finals: []string{budgetFinalJSON}}
			run := runBudgetEntrypoint(t, f)
			if got := countNotes(f); got != 0 {
				t.Errorf("%d notes, want none", got)
			}
			if run.result["agentOutcome"] != nil || len(f.requests()) < 41 {
				t.Errorf("the step was cut short: agentOutcome %v after %d requests", run.result["agentOutcome"], len(f.requests()))
			}
		})
	}
}

// Reading everything a second time is free: an earlier result may have been
// trimmed out of the conversation.
func TestSecondLookIsFree_1358(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for n := 1; n <= 25; n++ {
		files["f-"+roundTag(n)+".txt"] = "file " + roundTag(n)
	}
	f := &fakeLLM{
		calls:     func(n int) []call { return []call{readCall("f-" + roundTag((n-1)%25+1) + ".txt")} },
		stopAfter: 50, files: files, task: circleTask("", circleTools), finals: []string{budgetFinalJSON},
	}
	run := runBudgetEntrypoint(t, f)
	if got := countNotes(f); got != 0 || run.result["agentOutcome"] != nil {
		t.Errorf("%d notes, agentOutcome %v; want none", got, run.result["agentOutcome"])
	}
}

// One turn may hold many calls. The tools stay until the model has answered
// once after its first note.
func TestCircleInOneTurnGetsAChanceToStop_1358(t *testing.T) {
	t.Parallel()
	f := &fakeLLM{
		calls: func(int) []call {
			var out []call
			for i := 0; i < 30; i++ {
				out = append(out, readCall([]string{"a.txt", "b.txt", "c.txt"}[i%3]))
			}
			return out
		},
		stopAfter: 1, files: circleFiles(), task: circleTask("", circleTools), finals: []string{budgetFinalJSON},
	}
	run := runBudgetEntrypoint(t, f)
	if countNotes(f) == 0 {
		t.Error("no note after 24 repeats in one turn")
	}
	if run.result["agentOutcome"] != nil {
		t.Errorf("agentOutcome %v: the step was ended before the model could read the note", run.result["agentOutcome"])
	}
}

// Warm mode runs every task in one shell: a stop of one task must not label the
// next one.
func TestStopLabelsDoNotReachTheNextWarmTask_1358(t *testing.T) {
	for _, stale := range []string{"ITERATION_CAP_DETAIL=old", "DEGENERATE_LOOP_DETAIL=old", "CIRCLE_COUNT=50"} {
		t.Run(stale, func(t *testing.T) {
			t.Parallel()
			f := &fakeLLM{
				toolCmd: func(n int) string { return fillCmd(n, 100) }, stopAfter: 1,
				prelude: stale, task: circleTask("", circleTools), finals: []string{budgetFinalJSON},
			}
			if run := runBudgetEntrypoint(t, f); run.result["agentOutcome"] != nil {
				t.Errorf("agentOutcome %v came from the task before", run.result["agentOutcome"])
			}
		})
	}
}

// rereads counts the rounds that read a file again, and in how many of them an
// earlier read of it was still whole in the request the model had answered.
func rereads(f *fakeLLM, files map[string]string) (again, whole int) {
	for i, r := range f.requests() {
		round := i + 1
		if r.tools < 2 || round <= 3 {
			continue
		}
		body := files[incidentRound(round)[0].args["path"].(string)]
		again++
		for _, m := range r.msgs {
			if s, _ := m["content"].(string); m["role"] == "tool" && strings.Contains(s, body) {
				whole++
				break
			}
		}
	}
	return again, whole
}

// Trimming does not explain the incident's re-reading: with files of its sizes in
// a window of 122,880 tokens, every file read again was still whole in the
// conversation.
func TestCirclingFilesWereStillInTheConversation_1358(t *testing.T) {
	t.Parallel()
	files := circleFiles()
	f := &fakeLLM{calls: incidentRound, files: files, task: circleTask(owedFile, circleTools), finals: []string{budgetFinalJSON}}
	runBudgetEntrypoint(t, f, "VORNIK_MAX_TOOL_ITERATIONS=100", "VORNIK_LLM_CONTEXT_SIZE=122880", "VORNIK_LLM_MAX_TOKENS=32768")
	again, whole := rereads(f, files)
	t.Logf("read again %d times, %d times with the text still in the request", again, whole)
	if again < 20 || whole != again {
		t.Errorf("read again %d times, %d with the text still there", again, whole)
	}
}
