package executor

// GitHub #1372 (missions design 10.28.1). In a trial with a local model a job
// left lists/rejected.csv with its heading only. The check of the columns
// passed, the job said that nothing was removed, and 2 lines of the person were
// gone. In the same trial a job kept a line whose quote it had not found.
//
// Found at: e2e-lane (a real daemon with real agents).
// Regression test at: executor-e2e TestRequireCSV1372_AJobCannotLoseALine.
// Lower because: which files a model empties is chance; here the real executor
// loop and real git run around an agent that always does it.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

const (
	head1372     = "name,page,quote,status,last_checked\n"
	lineA1372    = "Alpha,https://a.example/,Alpha is open,applied,2026-12-01\n"
	lineB1372    = "Beta,https://b.example/,Beta is open,new,2026-12-01\n"
	rejHead1372  = "name,page,reason\n"
	rejected1372 = rejHead1372 + "Gamma,https://c.example/,closed\nDelta,https://d.example/,too far\n"
)

func keepRules1372() []registry.WorkflowCSV {
	return []registry.WorkflowCSV{
		{File: "project/lists/entries.csv", Columns: []string{"name", "page", "quote", "status", "last_checked"}, Filled: []string{"name", "page", "quote", "last_checked"},
			KeepLinesBy: "name", OwnColumns: map[string]string{"status": "new"}, Quote: &registry.WorkflowCSVQuote{Text: "quote", Page: "page", Checked: "last_checked"}},
		{File: "project/lists/rejected.csv", Columns: []string{"name", "page", "reason"}, Filled: []string{"name", "page"}, KeepLinesBy: "name", OpenedPage: "page"},
	}
}

// job1372 is what one run of the agent does: the files it leaves and the pages
// it opened (address to web_fetch answer).
type job1372 struct {
	entries, rejected string
	commit            bool // the agent commits its work itself
	pages             map[string]string
	bulk              int // further results of the largest size that is read
}

// runJob1372 runs a task of one step in a project that holds the two lists. It
// returns the task's end, the step's error, the prompt of the last run and the
// project's folder.
func runJob1372(t *testing.T, rules []registry.WorkflowCSV, runs ...job1372) (failure, prompt, project string) {
	t.Helper()
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	project = filepath.Join(root, "p1")
	write := func(dir, entries, rejected string) {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "lists"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "lists", "entries.csv"), []byte(entries), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "lists", "rejected.csv"), []byte(rejected), 0o600))
	}
	commit := func(dir string) {
		out, err := exec.Command("git", "-C", dir, "add", "lists").CombinedOutput()
		require.NoError(t, err, string(out))
		out, err = exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "lists").CombinedOutput()
		require.NoError(t, err, string(out))
	}
	write(project, head1372+lineA1372+lineB1372, rejected1372)
	commit(project)

	done := `{"status":"COMPLETED","message":"nothing was removed"}`
	h := newResumeHarness(t, []string{done, done, done}, nil)
	h.e.config.ProjectWorkspacePath = root
	wf := h.e.workflows.(*MockWorkflowResolver).workflows["wf1"]
	wf.Entrypoint = "check"
	wf.Steps = map[string]registry.WorkflowStep{"check": {Type: "agent", Role: "worker", OnSuccess: "done", RequireCSV: rules}}
	task, err := h.tr.Get(context.Background(), resumeTaskID)
	require.NoError(t, err)
	task.MaxAttempts = 1
	n := 0
	h.rt.onStart = func(c *runtime.ContainerConfig) {
		run := runs[min(n, len(runs)-1)]
		n++
		if in, err := os.ReadFile(filepath.Join(c.InputDir, "task.json")); err == nil {
			prompt = string(in)
		}
		write(c.ProjectDir, run.entries, run.rejected)
		if run.commit {
			commit(c.ProjectDir)
		}
		results := filepath.Join(c.WorkspaceDir, ".tool_results")
		require.NoError(t, os.MkdirAll(results, 0o755))
		// The agent reads its own table too: a file with the quote is no page.
		require.NoError(t, os.WriteFile(filepath.Join(results, "read.txt"), []byte(run.entries), 0o600))
		for i := range run.bulk {
			f, err := os.Create(filepath.Join(results, fmt.Sprintf("bulk%d.txt", i)))
			require.NoError(t, err)
			require.NoError(t, f.Truncate(csvReadCap)) // sparse: it takes no space
			require.NoError(t, f.Close())
		}
		i := 0
		for url, body := range run.pages {
			i++
			answer, _ := json.Marshal(map[string]any{"body": body})
			text := `{"status":200,"final_url":"` + url + `",` + strings.TrimPrefix(string(answer), "{")
			require.NoError(t, os.WriteFile(filepath.Join(results, string(rune('a'+i))+".txt"), []byte(text), 0o600))
		}
	}
	h.run(t)
	require.Equal(t, min(len(runs), 2), min(n, 2), "each run was used")
	got, err := h.tr.Get(context.Background(), resumeTaskID)
	require.NoError(t, err)
	if got.Status != persistence.TaskStatusCompleted {
		for _, x := range h.executions(t) {
			if x.ErrorMessage != nil {
				failure += *x.ErrorMessage
			}
		}
		require.NotEmpty(t, failure, "a job that did not complete says why")
	}
	return failure, prompt, project
}

func TestRequireCSV1372_AJobCannotLoseALine(t *testing.T) {
	all := head1372 + lineA1372 + lineB1372
	onlyA := head1372 + lineA1372
	pageE := map[string]string{"https://e.example/talks": "<h1>Epsilon</h1><p>The <b>call</b> is\nopen &amp; free.</p>"}
	noE := "Epsilon,https://www.e.example/talks,does not say that it is open\n"
	lineE := "Epsilon,https://e.example/talks/,The call is open & free.,new,2026-12-25\n"
	for name, tc := range map[string]struct {
		runs  []job1372
		says  []string // the end of the task; none: it completed
		never string
	}{
		"nothing changed":           {runs: []job1372{{entries: all, rejected: rejected1372}}},
		"the list is emptied twice": {runs: []job1372{{entries: all, rejected: rejHead1372}, {entries: all, rejected: rejHead1372}}, says: []string{"rejected.csv: 2 line(s)", `"Gamma", "Delta"`}},
		"emptied by a commit":       {runs: []job1372{{entries: all, rejected: rejHead1372, commit: true}, {entries: all, rejected: rejHead1372}}, says: []string{`"Gamma", "Delta"`}},
		"emptied, then put back":    {runs: []job1372{{entries: all, rejected: rejHead1372}, {entries: all, rejected: rejected1372}}},
		"one entry is gone":         {runs: []job1372{{entries: onlyA, rejected: rejected1372}, {entries: onlyA, rejected: rejected1372}}, says: []string{"entries.csv: 1 line(s)", `"Beta"`}, never: "Alpha"},
		"one entry has moved":       {runs: []job1372{{entries: onlyA, rejected: rejected1372 + "beta,https://b.example/,closed\n"}}},
		"the person's word changed": {runs: []job1372{{entries: strings.Replace(all, "applied", "new", 1), rejected: rejected1372}, {entries: strings.Replace(all, "applied", "new", 1), rejected: rejected1372}}, says: []string{"status belongs to a person", `"Alpha"`}, never: "Beta"},
		"the person's line moved":   {runs: []job1372{{entries: head1372 + lineB1372, rejected: rejected1372 + "Alpha,https://a.example/,closed\n"}, {entries: head1372 + lineB1372, rejected: rejected1372 + "Alpha,https://a.example/,closed\n"}}, says: []string{"stay in this file", `"Alpha"`}},
		"a new line on its page":    {runs: []job1372{{entries: all + lineE, rejected: rejected1372, pages: pageE}}},
		"a sentence not on it":      {runs: []job1372{{entries: all + strings.Replace(lineE, "free", "cheap", 1), rejected: rejected1372, pages: pageE}, {entries: all + strings.Replace(lineE, "free", "cheap", 1), rejected: rejected1372, pages: pageE}}, says: []string{"quote is not on the page", `"Epsilon"`}},
		"a page nobody opened":      {runs: []job1372{{entries: all + lineE, rejected: rejected1372}, {entries: all + lineE, rejected: rejected1372}}, says: []string{"was not opened in this run", `"Epsilon"`}},
		"an old line, looked at again without its sentence": {runs: []job1372{
			{entries: strings.Replace(all, "new,2026-12-01", "new,2026-12-25", 1), rejected: rejected1372, pages: map[string]string{"https://b.example": "Beta is closed"}},
			{entries: onlyA, rejected: rejected1372 + "Beta,https://b.example/,closed\n"}}},
		// In the second trial 4 of 7 wrong rejections had the reason "own page not opened".
		"rejected without a look":               {runs: []job1372{{entries: all, rejected: rejected1372 + noE}, {entries: all, rejected: rejected1372 + noE}}, says: []string{"rejected.csv: the page was not opened", `"Epsilon"`, "open the page first, or leave the candidate out of both files"}, never: "Gamma"},
		"rejected without a look, then left":    {runs: []job1372{{entries: all, rejected: rejected1372 + noE}, {entries: all, rejected: rejected1372}}},
		"rejected after a look":                 {runs: []job1372{{entries: all, rejected: rejected1372 + noE, pages: pageE}}},
		"a new line with a word for the person": {runs: []job1372{{entries: all + strings.Replace(lineE, ",new,", ",good,", 1), rejected: rejected1372, pages: pageE}, {entries: all + lineE, rejected: rejected1372, pages: pageE}}},
	} {
		t.Run(name, func(t *testing.T) {
			failure, prompt, project := runJob1372(t, keepRules1372(), tc.runs...)
			if len(tc.says) == 0 {
				require.Empty(t, failure)
			}
			for _, text := range tc.says {
				require.Contains(t, failure, text)
			}
			if tc.never != "" {
				require.NotContains(t, failure, tc.never)
			}
			if len(tc.runs) > 1 {
				require.Contains(t, prompt, "CSV CONTRACT", "the second run is told")
			}
			kept, err := os.ReadFile(filepath.Join(project, "lists", "rejected.csv"))
			require.NoError(t, err)
			require.Contains(t, string(kept), "Gamma", "the person's folder never loses a line")
		})
	}
	// Control: without the option nothing holds the lines, as before.
	rules := keepRules1372()
	for i := range rules {
		rules[i].KeepLinesBy, rules[i].OwnColumns, rules[i].Quote, rules[i].OpenedPage = "", nil, nil, ""
	}
	failure, _, project := runJob1372(t, rules, job1372{entries: all, rejected: rejHead1372})
	require.Empty(t, failure)
	kept, err := os.ReadFile(filepath.Join(project, "lists", "rejected.csv"))
	require.NoError(t, err)
	require.NotContains(t, string(kept), "Gamma")
}

// Where the state before the job cannot be read, the step is refused: "nothing
// is lost" is never said without a look.
func TestRequireCSV1372_NoStateBeforeTheJobIsARefusal(t *testing.T) {
	project := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(project, "lists"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(project, "lists", "rejected.csv"), []byte(rejected1372), 0o600))
	v := (&Executor{}).csvFilesParticipant(context.Background(), &StepOutcome{StepID: "check", WorkspaceDir: t.TempDir(), ProjectDir: project,
		Task: &persistence.Task{ID: "t"}, Step: &registry.WorkflowStep{RequireCSV: keepRules1372()[1:]}})
	require.True(t, v.Refused)
	require.Contains(t, v.Reason, "what it held before the job cannot be read")
}

// The table was damaged before the job: a line without a name cannot be
// followed, so it is not passed over in silence (review of 10.28.1).
func TestRequireCSV1372_ALineWithoutANameIsNotPassedOver(t *testing.T) {
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	repo := filepath.Join(root, "p1")
	rules := keepRules1372()[1:]
	e := &Executor{}
	for body, says := range map[string]string{
		rejHead1372 + ",https://c.example/,closed\n": "a line without a name",
		rejHead1372 + ",,\nGamma,b,c\n":              "",
		"company,page\nA,b\n":                        "no table with a column",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, "rejected.csv"), []byte(body), 0o600))
		rules[0].File = "project/rejected.csv"
		for _, args := range [][]string{{"add", "rejected.csv"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x"}} {
			out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
			require.NoError(t, err, string(out))
		}
		wt, err := createWorktree(context.Background(), repo, "t1", e.logger)
		require.NoError(t, err)
		_, _, problem := e.csvBefore(context.Background(), &StepOutcome{ProjectDir: wt, Task: &persistence.Task{ID: "t1"}}, rules)
		if says == "" {
			require.Empty(t, problem)
		} else {
			require.Contains(t, problem, says)
		}
		removeWorktree(context.Background(), repo, wt, "t1", e.logger)
	}
}

func TestCSVLines1372_AsASpreadsheetSavesThem(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		ok   bool
		want []string
	}{
		"commas":           {"name,page\nA,1\n", true, []string{"A"}},
		"semicolons":       {"\ufeffname;page\r\nA;1\r\nB;2\r\n", true, []string{"A", "B"}},
		"too few fields":   {"name,page\nA\n", true, []string{"A"}},
		"no file":          {"", true, nil},
		"without the name": {"company,page\nA,1\n", false, nil},
	} {
		lines, ok := csvLines([]byte(tc.body), "name")
		require.Equal(t, tc.ok, ok, name)
		var got []string
		for _, l := range lines {
			got = append(got, l["name"])
		}
		require.Equal(t, tc.want, got, name)
	}
}

// GitHub #1406: the agent can write into the folder of its tool results, and
// the daemon read up to 500 files of 4 MB and kept their words in memory. Past
// a total nothing is taken for a page, so a new line is refused, not passed.
func TestRequireCSV1406_TheResultsHaveATotalLimit(t *testing.T) {
	all := head1372 + lineA1372 + lineB1372
	added := all + "Epsilon,https://e.example/talks,The call is open,new,2026-12-25\n"
	page := map[string]string{"https://e.example/talks": "The call is open."}
	within, over := toolResultsReadCap/csvReadCap-1, toolResultsReadCap/csvReadCap+1

	failure, _, _ := runJob1372(t, keepRules1372(), job1372{entries: added, rejected: rejected1372, pages: page, bulk: within})
	require.Empty(t, failure)
	tooMuch := job1372{entries: added, rejected: rejected1372, pages: page, bulk: over}
	failure, _, _ = runJob1372(t, keepRules1372(), tooMuch, tooMuch)
	require.Contains(t, failure, "tool results are larger than 64 MB together")
	// A job that adds nothing needs no page.
	failure, _, _ = runJob1372(t, keepRules1372(), job1372{entries: all, rejected: rejected1372, bulk: over})
	require.Empty(t, failure)
}

func TestFetchedPage1372_WhatCountsAsAPage(t *testing.T) {
	page := func(result string) string {
		p, ok := fetchedPageOf([]byte(result))
		if !ok {
			return ""
		}
		return p.url + " " + p.words
	}
	require.Equal(t, "https://a.example/x callisopen", page(`{"status":200,"final_url":"https://a.example/x","body":"<script>no</script><p>Call <i>is</i> open!</p>","truncated":false}`))
	require.Equal(t, "https://a.example/x callisopen", page("A note.\n\n"+`{"status":200,"final_url":"https:\/\/a.example\/x","body":"Call is\nopen","truncated":false}`), "after a note of the agent")
	require.Equal(t, "https://a.example/x callisop", page(`{"status":200,"final_url":"https://a.example/x","body":"Call is op\u00`), "cut in the middle of a character")
	require.Empty(t, page(`{"status":404,"final_url":"https://a.example/x","body":"Call is open"}`), "a page that did not open")
	require.Empty(t, page("name,quote\nA,Call is open\n"))
	for _, same := range []string{"http://A.example/x/", "https://www.a.example/x#top"} {
		require.True(t, samePage("https://a.example/x", same), same)
	}
	for _, other := range []string{"https://a.example/", "https://a.example/x?p=2", "https://a.example/X", "https://b.example/x"} {
		require.False(t, samePage("https://a.example/x", other), other)
	}
}
