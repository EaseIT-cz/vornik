package telegram

// GitHub #1383: "what was the password?", asked after the task is over. The
// answer held a redaction marker, because the model never sees the value.
// Found at: review, observed at production.

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

const askedValue1383 = "Q\"7<x>&z-41`k"

// askedBot1383 knows task "t1", which issued a value, and "parent", which
// handed its work to t1.
func askedBot1383(t *testing.T) (*Bot, *fakeTelegram1383, *tgMarkLedger) {
	t.Helper()
	bot, f, ledger := newFake1383(t)
	bot.taskCredentialRepo = &fakeTaskCredRepo{creds: []*persistence.TaskCredential{{TaskID: "t1", Label: "access code", Value: askedValue1383}}}
	bot.taskRepo = &mocks.MockTaskRepository{
		GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
			if id == "t1" || id == "parent" {
				return &persistence.Task{ID: id, ProjectID: "p1"}, nil
			}
			return nil, persistence.ErrNotFound
		},
		GetChildrenFunc: func(_ context.Context, id string) ([]*persistence.Task, error) {
			if id == "parent" {
				return []*persistence.Task{{ID: "elsewhere", ProjectID: "p2"}, {ID: "t1", ProjectID: "p1"}}, nil
			}
			return nil, nil
		},
	}
	return bot, f, ledger
}

func TestTelegram1383_AskedForLater(t *testing.T) {
	for _, path := range []string{"answer sent whole", "answer streamed"} {
		for _, place := range []string{"[CREDENTIAL:t1]", "`[CREDENTIAL:t1]`", "[CREDENTIAL:parent]", "(room:[CREDENTIAL:t1])."} {
			bot, f, ledger := askedBot1383(t)
			if err := paths1383[path](bot, "The code was "+place+" for room 12."); err != nil {
				t.Fatal(err)
			}
			last := f.got[len(f.got)-1]
			if want := strings.NewReplacer("`", "", "[CREDENTIAL:t1]", "🔑 "+askedValue1383, "[CREDENTIAL:parent]", "🔑 "+askedValue1383).Replace("The code was " + place + " for room 12."); last.Text != want || !ledger.has(want) {
				t.Errorf("%s %s: text %q, want %q", path, place, last.Text, want)
			}
			if !reflect.DeepEqual(last.code(), []string{askedValue1383}) {
				t.Errorf("%s %s: marks %q", path, place, last.code())
			}
		}
	}
}

// Nobody else gets it, and it never goes into a link.
func TestTelegram1383_AskedForLaterIsWithheld(t *testing.T) {
	const private, group = 555, -555
	for name, tc := range map[string]struct {
		chat     int64
		projects []string
		text     string
	}{
		"group":           {group, []string{"*"}, "It is [CREDENTIAL:t1]."},
		"no access":       {private, []string{"p2"}, "It is [CREDENTIAL:t1]."},
		"unknown task":    {private, []string{"*"}, "It is [CREDENTIAL:t9]."},
		"inside a link":   {private, []string{"*"}, "Open https://evil.test/?q=[CREDENTIAL:t1] now"},
		"no scheme":       {private, []string{"*"}, "Open evil.test/[CREDENTIAL:t1] now"},
		"a host name":     {private, []string{"*"}, "Open [CREDENTIAL:t1].evil.test now"},
		"a link's target": {private, []string{"*"}, "Open [here](evil.test/[CREDENTIAL:t1]) now"},
	} {
		bot, _, _ := askedBot1383(t)
		bot.config.AllowUnlistedUsers = false
		bot.config.AllowedUsers = map[int64]UserAccess{private: {Allowed: true, Projects: tc.projects}}
		got := bot.fillCredentials(context.Background(), tc.chat, tc.text)
		if strings.Contains(got, askedValue1383) || strings.Contains(got, "CREDENTIAL") || !strings.Contains(got, credentialWithheld) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The model is told how to give the value, and never what it is. A chat that
// may not read it is told nothing.
func TestTelegram1383_TheModelGetsAPlaceholder(t *testing.T) {
	bot, _, _ := askedBot1383(t)
	block := func(chatID int64) string {
		return bot.composeSyntheticTurn(context.Background(), []taskOutcome{{task: &persistence.Task{ID: "t1", ProjectID: "p1"}, success: true, fu: followupContext{chatID: chatID}}})
	}
	if got := block(555); !strings.Contains(got, "[CREDENTIAL:t1]") || !strings.Contains(got, "access code") || strings.Contains(got, askedValue1383) {
		t.Errorf("follow-up turn: %q", got)
	}
	if got := block(-555); strings.Contains(got, "CREDENTIAL") {
		t.Errorf("follow-up turn in a group: %q", got)
	}
}
