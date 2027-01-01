//go:build e2e_ui

package ui

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// A project from a template of the gallery, and its first task.
func TestProjectsCreateAndFirstTask(t *testing.T) {
	b := journey(t, testbed.Administrator, desktop)
	b.visit("/ui/projects/new")
	b.click(`a[href*="slug=personal-assistant"]`)
	b.settle()
	b.fill("#p_projectId", "post-room")
	b.fill("#p_displayName", "Post room")
	b.click(`form[action="/ui/projects/new"] button[type=submit]`)
	b.sees("Project created")
	b.click(`main a[href="/ui/projects/post-room/setup"]`)
	b.settle()
	b.visit("/ui/projects/post-room/tasks/new")
	b.fill("#prompt", "Say good morning to the post room.")
	b.choose("#workflowId", "answer")
	b.click(in("/ui/projects/post-room/tasks/new"))
	b.reaches("/ui/tasks/")
	id := strings.TrimPrefix(b.where(), "/ui/tasks/")
	id, _, _ = strings.Cut(id, "?")
	b.w.WaitTask(t, id, "COMPLETED")
	b.visit("/ui/tasks/" + id)
	b.sees("completed")
}

func TestProjectsAnswerAWaitingTask(t *testing.T) {
	const prompt = "Choose the poster for the autumn window"
	b := journey(t, testbed.Viewer, phone,
		testbed.Script{Marker: prompt, Final: testbed.AskUser("Which poster shall we use?", "The blue one", "The red one")})
	id := b.w.CreateTask(t, testbed.Shop, prompt+".", testbed.WorkflowPlan)
	b.w.WaitTask(t, id, "AWAITING_INPUT")
	b.visit("/ui/inbox")
	b.click(fmt.Sprintf(`main a[href*="/ui/tasks/%s"]`, id))
	b.settle()
	b.sees("Which poster shall we use?")
	b.click(`input[name=choice][value=option-2]`)
	b.fill("#taskAnswer", "Red sells better.")
	b.click(in("/ui/tasks/" + id + "/answer"))
	testbed.Until(t, "the task to have the answer", time.Minute, func() string {
		var n int
		err := b.w.DB(t).QueryRow("SELECT count(*) FROM task_messages WHERE task_id = ? AND content LIKE '%Red sells better%'", id).Scan(&n)
		if err == nil && n > 0 {
			return ""
		}
		return fmt.Sprint(n, err)
	})
	testbed.Until(t, "the task to go on", time.Minute, func() string {
		if s, _ := b.w.TaskStatus(t, id); s == "AWAITING_INPUT" {
			return s
		}
		return ""
	})
}

func TestProjectsReadAResult(t *testing.T) {
	x := example(t)
	b := journey(t, testbed.Viewer, desktop)
	b.visit("/ui/tasks/" + x.TaskDone)
	b.sees("19 bikes sold")
	file := `a[href="/ui/artifacts/` + x.Artifact + `"]`
	b.unfold(file)
	address := js[string](b, fmt.Sprintf(`document.querySelector(%q).href`, file))
	// A download has no page to look at: the link is fetched as the browser would.
	got := js[string](b, fmt.Sprintf(`(() => { const r = new XMLHttpRequest(); r.open('GET', %q, false); r.send(); return r.status + ' ' + r.responseText })()`, address))
	if !strings.HasPrefix(got, "200 ") || !strings.Contains(got, "| Blue | 12 |") {
		t.Errorf("the result file: %.200s", got)
	}
}

// These pages follow the work by themselves. Until #1381 none did: htmx had
// dropped the live trigger before its event source existed, and each page was
// only as fresh as its 30-second reserve. The reserve is off here.
func TestProjectsPagesFollowTheWork(t *testing.T) {
	for name, path := range map[string]string{
		"home": "/ui/?window=24h", "inbox": "/ui/inbox", "executions": "/ui/executions",
		"diagnostics": "/ui/diagnostics", "live": "/ui/live", "task": "/ui/tasks/%s"} {
		t.Run(name, func(t *testing.T) {
			prompt := "Oil every chain for the " + name + " page"
			goOn := make(chan struct{})
			finish := sync.OnceFunc(func() { close(goOn) })
			defer finish()
			b := journey(t, testbed.Administrator, desktop, testbed.Script{Marker: prompt, Hold: goOn, Final: testbed.Answer("Oiled.")})
			b.onEvents()
			id := b.w.CreateTask(t, testbed.Shop, prompt+".", "")
			b.w.WaitTask(t, id, "RUNNING") // the list of executions follows only running work
			b.visit(strings.Replace(path, "%s", id, 1))
			b.listening()
			// The task's page refreshes what is inside the part, the others the part.
			js[bool](b, `(() => { const e = document.querySelector('[hx-trigger^="sse:"]'); window.before = e.id.startsWith('task-') ? e.firstElementChild : e; return true })()`)
			if name == "task" { // its events are those of the console's own actions, here in another window
				b.w.Post(t, b.person, "/ui/tasks/"+id+"/pause", nil)
			}
			finish()
			testbed.Until(t, "the page to show the change by itself", 20*time.Second, func() string {
				if js[bool](b, `window.before.isConnected`) {
					return "still the old part"
				}
				return ""
			})
		})
	}
}

// A person who only has the project repairs its failed task: the link in Needs
// you opens a chat, and the second message goes on with it. Until 2026-12-26
// the link named no project and every message opened a new chat (GitHub #1440).
func TestProjectsRepairChatGoesOn(t *testing.T) {
	const why, next = "Why was the lamp not counted", "And what about the second lamp"
	b := journey(t, testbed.Viewer, phone,
		testbed.Script{Marker: next, Final: `{"message":"The second lamp is on the roof."}`},
		testbed.Script{Marker: why, Final: `{"message":"The first lamp was dark."}`})
	id := b.w.CreateTask(t, testbed.Shop, "Count the lamps in the yard.", testbed.WorkflowStrict)
	b.w.WaitTask(t, id, "FAILED")
	b.visit("/ui/inbox")
	b.click(fmt.Sprintf(`main a[href*="/ui/fixit/failed_task/%s"]`, id))
	b.settle()
	const send = `form[hx-post$="/message"] button[type=submit]`
	b.fill("textarea[name=message]", why)
	b.click(send)
	b.sees("The first lamp was dark.")
	b.fill("textarea[name=message]", next)
	b.click(send)
	b.sees("The second lamp is on the roof.")
	b.sees("The first lamp was dark.")
	if n := js[int](b, `document.querySelectorAll('#fixit-transcript input[name=session_id][form=fixit-message]').length`); n != 1 {
		t.Fatalf("the form has %d chat ids, want 1", n)
	}
}
