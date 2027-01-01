package agentadmin

// GitHub #1114 part 3 / #522 (push design, amendment 2026-12-15, change 2):
// define_workflow's schedule may name a push target. It renders
// token_from as the namespace's secret, grants that secret to the project
// in the same change, is part of the signature, is said in the approval
// sentence, and is refused before any approval when the daemon does not
// push or the URL is one the project could never reach.

import (
	"encoding/json"
	"strings"
	"testing"
)

func notifySchedule1114(url, cred string) *ScheduleInput {
	return &ScheduleInput{Cron: "0 8 * * *", Inputs: json.RawMessage(`{"month":"previous"}`),
		Notify: &ScheduleNotifyInput{URL: url, Credential: cred}}
}

func TestDefineWorkflow1114_ScheduleNotifyRendersAndGrants(t *testing.T) {
	tr := scheduleTree(t)
	c := scheduledWF(tr, notifySchedule1114("https://ha.example.org/api/webhook/abc", "HA_PUSH"))
	tr.mustClass(c, Widening)
	var wf, proj string
	for _, op := range c.Ops {
		switch {
		case strings.Contains(op.Path, "workflows/"):
			wf = op.Content
		case strings.Contains(op.Path, "projects/"):
			proj = op.Content
		}
	}
	if !strings.Contains(wf, "https://ha.example.org/api/webhook/abc") || !strings.Contains(wf, "secret://hermes/HA_PUSH") {
		t.Fatalf("workflow file:\n%s", wf)
	}
	if !strings.Contains(proj, "hermes/HA_PUSH") {
		t.Fatalf("the push credential is not granted to the project:\n%s", proj)
	}
	for _, want := range []string{"tell https://ha.example.org/api/webhook/abc when each run ends or needs you", "with your stored credential HA_PUSH as the bearer: its value is sent to ha.example.org each time", "no bearer while HA_PUSH is unset"} {
		if !strings.Contains(c.Sentence, want) {
			t.Errorf("sentence lacks %q: %s", want, c.Sentence)
		}
	}
	tr.apply(c)
	tr.mustClass(scheduledWF(tr, notifySchedule1114("https://ha.example.org/api/webhook/abc", "HA_PUSH")), Inert)
	for name, s := range map[string]*ScheduleInput{
		"url":        notifySchedule1114("https://ha.example.org/api/webhook/other", "HA_PUSH"),
		"credential": notifySchedule1114("https://ha.example.org/api/webhook/abc", "HA_PUSH2"),
		"none":       {Cron: "0 8 * * *", Inputs: json.RawMessage(`{"month":"previous"}`)},
	} {
		if got := scheduledWF(tr, s); got.Class != Widening {
			t.Errorf("changing notify's %s is %v, want widening", name, got.Class)
		}
	}
}

func TestDefineWorkflow1114_ScheduleNotifyRefusals(t *testing.T) {
	tr := scheduleTree(t)
	for name, c := range map[string]struct {
		s    *ScheduleInput
		says string
	}{
		"loopback":             {notifySchedule1114("http://127.0.0.1:8123/x", ""), "notify.url"},
		"private, not allowed": {notifySchedule1114("http://192.168.10.5:8123/x", ""), "allowed_cidrs"},
		"bad name":             {notifySchedule1114("https://ha.example.org/x", "ha-push"), "credential"},
		"no url":               {notifySchedule1114("", "HA_PUSH"), "notify.url"},
	} {
		got := scheduledWF(tr, c.s)
		if got.Class != Refused || !strings.Contains(got.Reason, c.says) {
			t.Errorf("%s: %v %q", name, got.Class, got.Reason)
		}
	}
	tr.pushOff = true
	if got := scheduledWF(tr, notifySchedule1114("https://ha.example.org/x", "")); got.Class != Refused || !strings.Contains(got.Reason, "does not push") {
		t.Errorf("push off: %v %q", got.Class, got.Reason)
	}
}

// request_credential accepts a credential a schedule's push uses
// ("add the server first" does not apply to it).
func TestRequestCredential1114_ASchedulePushTokenIsAUse(t *testing.T) {
	tr := scheduleTree(t)
	tr.apply(scheduledWF(tr, notifySchedule1114("https://ha.example.org/api/webhook/abc", "HA_PUSH")))
	c := tr.render(VerbRequestCredential, RequestCredentialInput{Project: "finance", Name: "HA_PUSH", Kind: CredentialSecret, Purpose: "the token Home Assistant checks on each push"})
	if c.Class == Refused {
		t.Fatalf("refused: %s", c.Reason)
	}
}
