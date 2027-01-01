//go:build e2e_journeys

package journeys

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// An issue becomes a draft pull request and gets its review (GitHub #1381,
// journey 3). The forge is testbed.GitHub, the workflows of the webhook road
// are the shipped ones. Run these tests with
//
//	go test -tags=e2e_http,e2e_journeys -run '^TestDraft' ./test/e2e/journeys/

const (
	bell      = 7 // the issue everybody may take
	bellTitle = "The bell does not ring"
	bellText  = "I press the lever and nothing happens."
	bellDraft = 41 // the first pull request of the stand-in

	workflowDraft = "e2e-draft" // a mission's workflow: change something, publish it

	reviewPrompt = "The previous step provided the change request's COMPLETE" // words of the workflow github-review
	reviewWords  = "The lever is mended, but no test shows it."
)

// team has the roles the shipped forge workflows name.
func team() string {
	var b strings.Builder
	b.WriteString("---\nswarmId: e2e-forge\ndisplayName: Repair team\nleadRole: lead\nroles:\n")
	for _, role := range []string{"lead", "coder", "tester", "reviewer"} {
		fmt.Fprintf(&b, "  - name: %s\n    description: The %s\n    model: %s\n    count: 1\n    runtimePolicy: ephemeral\n    systemPrompt: You are the %s.\n"+
			"    runtime:\n      image: ghcr.io/easeit-cz/vornik-agent:latest\n    permissions:\n      allowedTools: [file_read, file_write, run_shell, current_time]\n      delegationAllowed: %v\n",
			role, role, testbed.ModelName, role, role == "lead")
	}
	return b.String() + "---\n"
}

const draftWorkflow = `---
workflowId: ` + workflowDraft + `
displayName: Repair and publish
description: Repair and publish
version: "1.0"
entrypoint: repair
maxStepVisits: 2
maxIterations: 6
steps:
  repair:
    type: agent
    role: coder
    on_success: publish
    on_fail: failed
    timeout: 5m
  publish:
    type: system
    handler: forge.open_change_request
    description_from: repair
    on_success: done
    on_fail: failed
    timeout: 5m
terminals:
  done:
    status: COMPLETED
  failed:
    status: FAILED
---

## Prompts

### repair

Repair what the task names.
`

func shell(command string) []testbed.Step {
	return []testbed.Step{{ToolSuffix: "run_shell", Args: map[string]any{"command": command}}}
}

func result(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// repairTeam plays every role of the shipped workflows issue-fix,
// issue-subtask and github-review; the markers are words of their prompts.
func repairTeam() []testbed.Script {
	return []testbed.Script{
		{Marker: "You are triaging a GitHub issue", Final: result(map[string]any{"message": "One subtask.", "delegationMode": "SEQUENTIAL",
			"delegatedTasks": []map[string]string{{"workflow": "issue-subtask", "prompt": "Mend the lever of the bell."}}})},
		{Marker: "Implement EXACTLY the subtask", Steps: shell("echo mended > project/bell.txt"), Final: testbed.Answer("The lever is mended.")},
		{Marker: "RUN THE PROJECT'S TEST SUITE", Steps: shell("grep mended project/bell.txt"), Final: result(map[string]any{"message": "1 passed", "testing": map[string]any{"passed": true, "summary": "1 passed"}})},
		{Marker: "Review the AGGREGATE", Final: result(map[string]any{"message": "It rings.", "review": map[string]any{"approved": true, "summary": "It rings."}})},
		{Marker: reviewPrompt, Final: result(map[string]any{"message": reviewWords,
			"review": map[string]any{"approved": false, "feedback": reviewWords, "summary": "One finding."}})},
	}
}

// repairShop is a daemon whose project is a clone of the stand-in's repository.
func repairShop(t *testing.T, scripts ...testbed.Script) (*testbed.World, *testbed.GitHub) {
	t.Helper()
	gh := testbed.NewGitHub(t, map[string]string{"README.md": "# Bikes\n", "bell.txt": "broken\n"})
	gh.AddIssue(testbed.ForgeIssue{Number: bell, Title: bellTitle, Body: bellText, Labels: []string{"bug"}})
	w := testbed.Start(t, testbed.Options{Config: quickLease, Env: gh.Env, Scripts: append(scripts, repairTeam()...), Files: map[string]string{
		"swarms/e2e-forge.md":                team(),
		"workflows/" + workflowDraft + ".md": draftWorkflow,
		"projects/" + testbed.Shop + ".yaml": fmt.Sprintf("projectId: %q\ndisplayName: \"Bike shop\"\nswarmId: \"e2e-forge\"\ndefaultWorkflowId: %q\ndefaultPriority: 50\n"+
			"maxConcurrentTasks: 2\nmissions:\n  workflows: [%s]\n", testbed.Shop, workflowDraft, workflowDraft) + gh.Project("issue-fix", "github-review"),
	}})
	gh.Clone(w, testbed.Shop)
	t.Cleanup(func() {
		if f := gh.Forbidden(); len(f) > 0 {
			t.Errorf("the daemon did what it must never do: %q", f)
		}
		if u := gh.Unknown(); len(u) > 0 {
			t.Errorf("calls the stand-in does not know: %q", u)
		}
		if b := gh.Show(testbed.ForgeBranch, "bell.txt"); b != "broken" {
			t.Errorf("the default branch has changed: bell.txt says %q", b)
		}
		if f := w.Model.Failures(); len(f) > 0 {
			t.Errorf("the scripted model could not follow a script: %v", f)
		}
	})
	return w, gh
}

// deliver sends an event and returns the task it started.
func deliver(t *testing.T, w *testbed.World, gh *testbed.GitHub, id, event string, payload map[string]any) string {
	t.Helper()
	status, body := gh.Deliver(w, testbed.Shop, id, event, payload)
	var out struct {
		TaskID string `json:"taskId"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || status >= 300 || out.TaskID == "" {
		t.Fatalf("delivery %s: HTTP %d, %v: %s", id, status, err, body)
	}
	return out.TaskID
}

func labeled(t *testing.T, w *testbed.World, gh *testbed.GitHub, id string) string {
	t.Helper()
	event, payload := gh.Labeled(bell)
	return deliver(t, w, gh, id, event, payload)
}

func completed(t *testing.T, w *testbed.World, id string) {
	t.Helper()
	if status, body := waitEnd(t, w, id); status != "COMPLETED" {
		t.Fatalf("task %s ended %s: %s", id, status, body)
	}
}

// oneDraft is the only pull request there is, and it is a draft.
func oneDraft(t *testing.T, gh *testbed.GitHub) testbed.PullRequest {
	t.Helper()
	prs := gh.Pulls()
	if len(prs) != 1 {
		t.Fatalf("%d pull requests, want one: %+v", len(prs), prs)
	}
	if !prs[0].Draft || prs[0].Base != testbed.ForgeBranch {
		t.Errorf("want a draft into %s: %+v", testbed.ForgeBranch, prs[0])
	}
	return prs[0]
}

var hiddenMark = regexp.MustCompile(`(?s)^(.*)\n\n<!-- vornik-ai-mark: (\S+) -->$`)

// markedAsAI asks the daemon's public door whether the text's mark is genuine
// and is for this very text, and looks for the notice a reader sees.
func markedAsAI(t *testing.T, w *testbed.World, what, text string) {
	t.Helper()
	m := hiddenMark.FindStringSubmatch(text)
	if m == nil {
		t.Errorf("%s has no AI mark at its end: %q", what, text)
		return
	}
	sum := sha256.Sum256([]byte(m[1]))
	var answer struct{ Valid, Matches bool }
	call(t, w, http.MethodPost, "/provenance/verify", map[string]string{"mark": m[2], "sha256": hex.EncodeToString(sum[:])}, &answer)
	if !answer.Valid || !answer.Matches {
		t.Errorf("the AI mark of %s does not verify: %+v", what, answer)
	}
	if _, notice, ok := strings.Cut(m[1], "\n\n---\n"); !ok || !strings.Contains(notice, "AI") {
		t.Errorf("%s does not tell its reader that an AI wrote it: %q", what, m[1])
	}
}

// Somebody labels an issue; GitHub says so; a draft with the change appears
// and gets its review.
func TestDraftFromALabeledIssue(t *testing.T) {
	t.Parallel()
	w, gh := repairShop(t)
	completed(t, w, labeled(t, w, gh, "delivery-1"))

	pr := oneDraft(t, gh)
	if pr.Title != "Fix #7: "+bellTitle || pr.Head != "fix/issue-7" || strings.Join(pr.Labels, " ") != "bug" {
		t.Errorf("title %q, branch %q, labels %q", pr.Title, pr.Head, pr.Labels)
	}
	for _, want := range []string{"Closes #7.", bellText} {
		if !strings.Contains(pr.Body, want) {
			t.Errorf("the draft's text lacks %q: %q", want, pr.Body)
		}
	}
	markedAsAI(t, w, "the draft", pr.Body)
	if got := gh.Show(pr.Head, "bell.txt"); got != "mended" {
		t.Errorf("bell.txt on the pushed branch says %q", got)
	}

	event, payload := gh.Pull("opened", pr.Number)
	completed(t, w, deliver(t, w, gh, "delivery-2", event, payload))
	pr = oneDraft(t, gh)
	if len(pr.Reviews) != 1 || !strings.Contains(pr.Reviews[0].Body, reviewWords) {
		t.Fatalf("want one review with the reviewer's words: %+v", pr.Reviews)
	}
	markedAsAI(t, w, "the review", pr.Reviews[0].Body)
}

const (
	draftCharter = "Keep the bells of the shop ringing"
	nextRound    = "Please work on the comments of draft 41"
	draftName    = "Mend the lever of the bell"
	remark       = "Please add a file that shows how to test it."
)

// repairMission takes the oldest issue from the list; told to, it works on the
// comments of its draft.
func repairMission(issue int) []testbed.Script {
	first := []testbed.Step{
		{ToolSuffix: "mission_issues", Args: map[string]any{}},
		{ToolSuffix: "create_task", Args: map[string]any{"type": "repair", "prompt": "Mend the bell.", "issue": issue}},
	}
	described := func(title string) string {
		return result(map[string]any{"message": title + ".", "change_request": map[string]string{"title": title, "text": "The lever moves again."}})
	}
	return []testbed.Script{
		{Marker: nextRound, Final: "I work on the comments.", Steps: append(first[:2:2],
			testbed.Step{ToolSuffix: "create_task", Args: map[string]any{"type": "repair", "prompt": "Work on the comments.", "draft": bellDraft}})},
		{Marker: draftCharter, Final: "I started with the bell.", Steps: first},
		{Marker: "This task works on draft #41", Final: described("Say how to test the bell"), Steps: shell("cp project/bell.txt project/bell_test.txt")},
		{Marker: "Repair what the task names", Final: described(draftName), Steps: shell("echo mended > project/bell.txt")},
	}
}

// tasks are the project's tasks, the oldest first.
func tasks(t *testing.T, w *testbed.World) (ids []string) {
	t.Helper()
	var list struct {
		Tasks []struct{ TaskID string }
	}
	call(t, w, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/tasks?pageSize=100", nil, &list)
	for _, task := range list.Tasks {
		ids = append(ids, task.TaskID)
	}
	slices.Sort(ids) // an id begins with the time
	return ids
}

// waitTasks waits until the project has n tasks and returns the last.
func waitTasks(t *testing.T, w *testbed.World, n int) string {
	t.Helper()
	var ids []string
	testbed.Until(t, fmt.Sprintf("task %d of the project", n), patience, func() string {
		if ids = tasks(t, w); len(ids) >= n {
			return ""
		}
		return fmt.Sprint(ids)
	})
	return ids[n-1]
}

// asked is the first prompt that contains part, as the model got it.
func asked(t *testing.T, w *testbed.World, part string) string {
	t.Helper()
	for _, prompt := range w.Model.FirstTurns() {
		if strings.Contains(prompt, part) {
			return prompt
		}
	}
	t.Fatalf("the model was never asked with %q", part)
	return ""
}

// A mission takes the issue, its draft gets a review, a person's comment and a
// red check, and the second round goes to the same draft.
func TestDraftOfAMissionAndItsSecondRound(t *testing.T) {
	t.Parallel()
	w, gh := repairShop(t, repairMission(bell)...)
	mission := w.StartMission(t, testbed.Shop, draftCharter+".")
	completed(t, w, waitTasks(t, w, 1))

	pr := oneDraft(t, gh)
	if pr.Number != bellDraft || pr.Title != draftName || !strings.HasPrefix(pr.Head, "mission/issue-7-") {
		t.Errorf("number %d, title %q, branch %q", pr.Number, pr.Title, pr.Head)
	}
	if !strings.Contains(pr.Body, "Refs #7.") || !strings.Contains(pr.Body, "The lever moves again.") {
		t.Errorf("the draft's text: %q", pr.Body)
	}
	markedAsAI(t, w, "the draft", pr.Body)
	first := gh.Head(pr.Head)

	event, payload := gh.Pull("opened", pr.Number)
	completed(t, w, deliver(t, w, gh, "delivery-1", event, payload))
	if pr = oneDraft(t, gh); len(pr.Reviews) != 1 {
		t.Fatalf("want one review: %+v", pr.Reviews)
	}

	gh.Comment(pr.Number, remark)
	gh.FailCheck(pr.Number, "unit tests")
	w.WaitMission(t, testbed.Shop, mission, func(m testbed.Mission) bool { return !m.Running })
	call(t, w, http.MethodPost, "/api/v1/projects/"+testbed.Shop+"/missions/"+mission+"/say", map[string]string{"text": nextRound + "."}, nil)
	completed(t, w, waitTasks(t, w, 3))
	round := asked(t, w, "This task works on draft #41")
	for _, want := range []string{reviewWords, remark, "unit tests", testbed.ForgeJobLog} {
		if !strings.Contains(round, want) {
			t.Errorf("the second round was not told %q", want)
		}
	}
	pr = oneDraft(t, gh)
	if n := gh.Commits(pr.Head); n != 2 {
		t.Errorf("the draft has %d commits, want one of each round", n)
	}
	if second := gh.Head(pr.Head); second == first || gh.Show(second+"^", "bell.txt") != "mended" {
		t.Errorf("the second round is not on top of the first: %s, then %s", first, second)
	}
	if got := gh.Show(pr.Head, "bell_test.txt"); got != "mended" {
		t.Errorf("the second round did not begin with the draft's change: %q", got)
	}
	if len(pr.Comments) != 2 {
		t.Fatalf("want the person's comment and one of the mission: %+v", pr.Comments)
	}
	markedAsAI(t, w, "the round's comment", pr.Comments[1].Body)

	event, payload = gh.Pull("synchronize", pr.Number)
	completed(t, w, deliver(t, w, gh, "delivery-2", event, payload))
	if pr = oneDraft(t, gh); len(pr.Reviews) != 2 {
		t.Errorf("want a second review, of the second round: %+v", pr.Reviews)
	}
	turns := w.Model.FirstTurns()
	slices.Reverse(turns)
	last := turns[slices.IndexFunc(turns, func(s string) bool { return strings.Contains(s, reviewPrompt) })]
	if !strings.Contains(last, "bell_test.txt") || strings.Contains(last, "-broken") {
		t.Errorf("the second review was not given the second round's change alone: %s", last)
	}
}

// An issue that somebody is assigned to is that person's: the mission's list
// leaves it out, and asking for it by its number starts nothing. (A label put
// on an assigned issue does start the webhook's workflow: the label is a
// person's word.)
func TestDraftNotOfAnAssignedIssue(t *testing.T) {
	t.Parallel()
	w, gh := repairShop(t, repairMission(8)...)
	gh.AddIssue(testbed.ForgeIssue{Number: 8, Title: "The saddle is loose", Body: "It turns.", Labels: []string{"bug"}, Assignee: "a-person"})
	mission := w.StartMission(t, testbed.Shop, draftCharter+".")
	w.WaitMission(t, testbed.Shop, mission, func(m testbed.Mission) bool { return m.Turn > 0 && !m.Running })
	said := call(t, w, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/missions/"+mission, nil, nil)
	for _, want := range []string{"1 assigned", bellTitle, "issue 8 is assigned"} {
		if !strings.Contains(said, want) {
			t.Errorf("the mission was not told %q: %s", want, said)
		}
	}
	if strings.Contains(said, "The saddle is loose") {
		t.Errorf("the list offers the assigned issue: %s", said)
	}
	if ids := tasks(t, w); len(ids) != 0 || len(gh.Pulls()) != 0 {
		t.Errorf("tasks %q and drafts %+v, want none", ids, gh.Pulls())
	}
}

// GitHub repeats a delivery it got no answer to, and anybody can post to the
// address.
func TestDraftOnlyOnceAndOnlyForASignedDelivery(t *testing.T) {
	t.Parallel()
	w, gh := repairShop(t)
	event, payload := gh.Labeled(bell)
	if status, body := gh.DeliverForged(w, testbed.Shop, "delivery-1", event, payload); status != http.StatusUnauthorized {
		t.Errorf("a wrong signature: HTTP %d: %s", status, body)
	}
	if ids := tasks(t, w); len(ids) != 0 {
		t.Errorf("a wrong signature started %q", ids)
	}
	var together sync.WaitGroup
	for range 4 {
		together.Go(func() {
			if status, body := gh.Deliver(w, testbed.Shop, "delivery-1", event, payload); status != http.StatusAccepted {
				t.Errorf("one of four equal deliveries: HTTP %d: %s", status, body)
			}
		})
	}
	together.Wait()
	id := waitTasks(t, w, 1)
	completed(t, w, id)
	if again := labeled(t, w, gh, "delivery-1"); again != id {
		t.Errorf("the repeated delivery is task %s, want %s", again, id)
	}
	if ids := tasks(t, w); len(ids) != 2 { // the issue's task and its one subtask
		t.Errorf("the tasks are %q", ids)
	}
	oneDraft(t, gh)
}

// draftQuestion is what a waiting task asks, and the address of the answer.
func draftQuestion(t *testing.T, w *testbed.World, id string) (text, answer string) {
	t.Helper()
	testbed.Until(t, "task "+id+" to ask", patience, func() string {
		status, body := taskStatus(t, w, id)
		if status == "AWAITING_INPUT" {
			return ""
		}
		return body
	})
	at := "/api/v1/projects/" + testbed.Shop + "/tasks/" + id + "/messages"
	var list struct {
		Messages []struct {
			ID, Content string
			Kind        string `json:"message_kind"`
		} `json:"messages"`
	}
	call(t, w, http.MethodGet, at, nil, &list)
	for _, m := range list.Messages {
		if m.Kind == "checkpoint" {
			text, answer = m.Content, at+"/"+m.ID+"/answer"
		}
	}
	if answer == "" {
		t.Fatalf("task %s waits and asks nothing: %+v", id, list)
	}
	return text, answer
}

// Labelled a second time, the issue is worked on again from the default
// branch. That work does not fit on the first draft's branch: nothing is
// forced, no second draft appears, and a person is asked.
func TestDraftIsNotReplacedWhenTheIssueIsLabeledAgain(t *testing.T) {
	t.Parallel()
	w, gh := repairShop(t)
	completed(t, w, labeled(t, w, gh, "delivery-1"))
	before := gh.Head(oneDraft(t, gh).Head)
	text, _ := draftQuestion(t, w, labeled(t, w, gh, "delivery-2"))
	if !strings.Contains(text, "fix/issue-7") {
		t.Errorf("the question does not name the branch: %q", text)
	}
	if now := gh.Head(oneDraft(t, gh).Head); now != before {
		t.Errorf("the draft's branch went from %s to %s", before, now)
	}
}

const (
	pullList = "GET /repos/" + testbed.ForgeRepo + "/pulls?"
	pullOpen = "POST /repos/" + testbed.ForgeRepo + "/pulls"
)

// workedOnce says that the issue was repaired once, whatever came between:
// one request to the coder, one commit in the only draft.
func workedOnce(t *testing.T, w *testbed.World, gh *testbed.GitHub, coder string) {
	t.Helper()
	n := 0
	for _, prompt := range w.Model.FirstTurns() {
		if strings.Contains(prompt, coder) {
			n++
		}
	}
	if commits := gh.Commits(oneDraft(t, gh).Head); n != 1 || commits != 1 {
		t.Errorf("the coder was asked %d times and the draft has %d commits, want one each", n, commits)
	}
}

// The forge fails when the work is done and only the draft is missing.
func TestDraftWhenTheForgeFails(t *testing.T) {
	limited := map[string]string{"Retry-After": "8", "X-RateLimit-Remaining": "0"}
	for name, c := range map[string]struct {
		fault testbed.ForgeFault
		opens int // requests to open the draft
	}{
		"an error 500":                 {testbed.ForgeFault{On: pullOpen, Times: 1, Status: 500}, 2},
		"a rate limit on reading":      {testbed.ForgeFault{On: pullList, Times: 1, Status: 403, Header: limited}, 1},
		"a rate limit on opening, 429": {testbed.ForgeFault{On: pullOpen, Times: 1, Status: 429, Header: limited}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, gh := repairShop(t)
			gh.Fault(c.fault)
			completed(t, w, labeled(t, w, gh, "delivery-1"))
			workedOnce(t, w, gh, "Implement EXACTLY the subtask")
			if n := gh.Requests(pullOpen); n != c.opens {
				t.Errorf("%d requests to open a draft, want %d", n, c.opens)
			}
		})
	}
	t.Run("under a mission's task", func(t *testing.T) {
		t.Parallel()
		w, gh := repairShop(t, repairMission(bell)...)
		gh.Fault(testbed.ForgeFault{On: pullOpen, Times: 1, Status: 500})
		w.StartMission(t, testbed.Shop, draftCharter+".")
		id := waitTasks(t, w, 1)
		text, answer := draftQuestion(t, w, id)
		if !strings.Contains(text, "mission/issue-7-") || len(gh.Pulls()) != 0 {
			t.Errorf("%d drafts, and the question does not name the branch: %q", len(gh.Pulls()), text)
		}
		call(t, w, http.MethodPost, answer, map[string]string{"content": "Try again."}, nil)
		completed(t, w, id)
		workedOnce(t, w, gh, "Repair what the task names")
	})
}

// The daemon dies when the branch is pushed and the draft is not there yet, or
// is there and the daemon does not know it.
func TestDraftWhenTheDaemonIsKilled(t *testing.T) {
	for moment, fault := range map[string]testbed.ForgeFault{
		"after the push":                       {On: pullList, Hold: true},
		"after the opening, before its answer": {On: pullOpen, Hold: true, Done: true},
	} {
		for road, start := range map[string]func(*testing.T, *testbed.World, *testbed.GitHub) (task, coder string){
			"by webhook": func(t *testing.T, w *testbed.World, gh *testbed.GitHub) (string, string) {
				return labeled(t, w, gh, "delivery-1"), "Implement EXACTLY the subtask"
			},
			"by a mission": func(t *testing.T, w *testbed.World, _ *testbed.GitHub) (string, string) {
				w.StartMission(t, testbed.Shop, draftCharter+".")
				return waitTasks(t, w, 1), "Repair what the task names"
			},
		} {
			t.Run(moment+", "+road, func(t *testing.T) {
				t.Parallel()
				w, gh := repairShop(t, repairMission(bell)...)
				held := gh.Fault(fault)
				id, coder := start(t, w, gh)
				select {
				case <-held:
				case <-time.After(patience):
					t.Fatal("the daemon never came to the pull request")
				}
				want := 0
				if fault.Done {
					want = 1
				}
				if branches, drafts := gh.Branches(), len(gh.Pulls()); len(branches) != 2 || drafts != want {
					t.Fatalf("not the moment this is about: branches %q, %d drafts", branches, drafts)
				}
				w.Kill()
				w.StartAgain(t)
				completed(t, w, id)
				workedOnce(t, w, gh, coder)
				if branches := gh.Branches(); len(branches) != 2 {
					t.Errorf("the branches are %q, want the first one again", branches)
				}
			})
		}
	}
}
