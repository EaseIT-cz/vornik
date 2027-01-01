package taskanswer_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/taskanswer"
)

// GitHub #1409: which answers are the abort option of a recovery question.
func TestAborts1409(t *testing.T) {
	const marked = `{"kind":"decision","options":[{"id":"again","label":"Try again"},{"id":"abort","label":"Ukončit","action":{"type":"abort"}}]}`
	const older = `{"kind":"decision","options":[{"id":"a","label":"Try again"},{"id":"c","label":"Abort with explanation"}]}`
	const ordinary = `{"kind":"decision","options":[{"id":"abort","label":"Abort the old deploy"},{"id":"b","label":"Wait"}]}`
	const longer = `{"kind":"decision","options":[{"id":"a","label":"Abort with explanation of the thin sourcing"},{"id":"b","label":"Wait"}]}`
	const reroute = `{"kind":"decision","options":[{"id":"abort","label":"abort with explanation","action":{"type":"reroute_workflow","workflow":"w"}}]}`
	for name, tc := range map[string]struct {
		meta, choice, text, why string
		yes                     bool
	}{
		"the choice":               {marked, "abort", "", "", true},
		"the choice in capitals":   {marked, " ABORT ", "", "", true},
		"the choice and its label": {marked, "abort", "Ukončit", "", true},
		"the choice and a reason":  {marked, "abort", "wrong month", "wrong month", true},
		"another choice":           {marked, "again", "abort", "", false},
		"an unknown choice":        {marked, "x", "abort", "", false},
		"the word":                 {marked, "", "Abort", "", true},
		"the word and a reason":    {marked, "", "abort: wrong month", "wrong month", true},
		"a dash":                   {marked, "", "abort – wrong month", "wrong month", true},
		"a new line":               {marked, "", "Abort\nwrong month", "wrong month", true},
		"the label":                {marked, "", "ukončit.", "", true},
		"not a command":            {marked, "", "do not abort", "", false},
		"a sentence":               {marked, "", "abort the upload of page 3 and try again", "", false},
		"a question":               {marked, "", "abort? why", "", false},
		"a longer word":            {marked, "", "aborted", "", false},
		"no words":                 {marked, "", " ", "", false},
		"asked before the mark":    {older, "c", "", "", true},
		"its word":                 {older, "", "abort", "", true},
		"an ordinary question":     {ordinary, "abort", "", "", false},
		"its word, ordinary":       {ordinary, "", "abort", "", false},
		"a longer label, ordinary": {longer, "a", "", "", false},
		"an option that reroutes":  {reroute, "abort", "", "", false},
		"no options":               {`{"kind":"review"}`, "", "abort", "", false},
		"no metadata":              {"", "abort", "abort", "", false},
		"broken metadata":          {"{", "abort", "abort", "", false},
	} {
		if why, yes := taskanswer.Aborts([]byte(tc.meta), tc.choice, tc.text); yes != tc.yes || why != tc.why {
			t.Errorf("%s: %q %v, want %q %v", name, why, yes, tc.why, tc.yes)
		}
	}
}

// The reason goes to chats and webhooks, so it is the stored, redacted answer.
func TestAbort1409_TheReasonIsRedactedAndBounded(t *testing.T) {
	const meta = `{"kind":"decision","options":[{"id":"a","label":"Again"},{"id":"abort","label":"x","action":{"type":"abort"}}]}`
	const token = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	detector, err := secrets.NewMultiDetector(secrets.Config{Patterns: secrets.EffectivePatterns(nil, nil), Allowlist: secrets.DefaultAllowlist()})
	if err != nil {
		t.Fatal(err)
	}
	for id, text := range map[string]string{"t1": "The key is " + token + ", sorry", "t2": strings.Repeat("long ", 3000)} {
		e := newEnv(t)
		cp := e.waiting(t, id, true)
		log := zerolog.Nop()
		msgs := auditredact.NewTaskMessages(e.msgs, detector, nil, &log)
		for _, words := range []string{"earlier", "earlier still"} {
			if err := msgs.Insert(context.Background(), &persistence.TaskMessage{TaskID: id, AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: persistence.TaskMessageKindMessage, Content: words}); err != nil {
				t.Fatal(err)
			}
		}
		answerID, err := taskanswer.Record(context.Background(), msgs, taskanswer.Input{TaskID: id, CheckpointID: cp, Content: text})
		if err != nil {
			t.Fatal(err)
		}
		out, err := taskanswer.Abort(context.Background(), e.tasks, msgs, nil, id, []byte(meta), "abort", answerID)
		if err != nil || !out.Transitioned {
			t.Fatalf("%+v, %v", out, err)
		}
		task, err := e.tasks.Get(context.Background(), id)
		if err != nil || task.Status != persistence.TaskStatusCancelled || task.LastError == nil || task.LastErrorClass == nil || *task.LastErrorClass != persistence.TaskFailureClassCancelled {
			t.Fatalf("task %+v, %v", task, err)
		}
		if why := *task.LastError; strings.Contains(why, token) || len(why) > 1100 || !strings.HasPrefix(why, "Stopped by a person: ") || strings.Contains(why, "earlier") {
			t.Errorf("%s: the reason is %d bytes: %.120q", id, len(why), why)
		}
		if id == "t1" && !strings.HasSuffix(*task.LastError, ", sorry") {
			t.Errorf("the words beside the secret are lost: %q", *task.LastError)
		}
		if again, err := taskanswer.Abort(context.Background(), e.tasks, msgs, nil, id, []byte(meta), "abort", answerID); err != nil || again.Transitioned {
			t.Errorf("a second abort: %+v, %v", again, err)
		}
	}
}
