package slack

// GitHub #1417: a reminder asks its channel, when it is sent, whether the
// person still has access. newRig1414 is the app of project alpha.

import (
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/conversation"
)

func TestMayStillRead1417(t *testing.T) {
	ch := newRig1414(t).ch
	for _, tc := range []struct {
		session, person, project string
		want                     bool
	}{
		{"T123/D1#main", "slack:U_of_alpha", "alpha", true},
		{"T123/D1#main", "slack:U_of_alpha", "", true}, // without a project: may they use this app
		{"T123/D1#main", "slack:U_of_beta", "alpha", false},
		{"T123/D1#main", "slack:U_of_beta", "", false},
		{"T123/D1#main", "slack:U_stranger", "", false},
		{"T123/D1#main", "slack:", "alpha", false},
		{"T999/D1#main", "slack:U_of_alpha", "alpha", false}, // another workspace
		{"T123/C_general#1.1", "slack:U_of_beta", "alpha", true},
	} {
		if got := conversation.MayStillRead(ch, tc.session, tc.person, tc.project); got != tc.want {
			t.Errorf("%s in %s, project %q: %v, want %v", tc.person, tc.session, tc.project, got, tc.want)
		}
	}
}

// An app's sender_allowlist is worth the app's one project. A person who was only
// on alpha's list was let through for the result of any project.
func TestMayStillRead1417_AnAllowlistIsWorthTheAppsProject(t *testing.T) {
	const listed = "U_listed"
	for name, shim := range map[string]*chatauth.Shim{
		"no accounts":           nil,
		"no account":            chatauth.New(fakeResolver{}, nil, zerolog.Nop()),
		"accounts not readable": chatauth.New(fakeResolver{err: errors.New("down")}, nil, zerolog.Nop()),
	} {
		ch := newRig1414(t).ch
		ch.SetIdentityShim(shim)
		if _, err := ch.SetInstallationAllowlists("T123", InstallationConfig{TeamID: "T123", SenderAllowlist: []string{listed}}); err != nil {
			t.Fatal(err)
		}
		for project, want := range map[string]bool{"alpha": true, "": true, "beta": false} {
			if got := conversation.MayStillRead(ch, "T123/D1#main", "slack:"+listed, project); got != want {
				t.Errorf("%s: project %q: %v, want %v", name, project, got, want)
			}
		}
	}
	// On alpha's list, with an account that has beta: each opens its own project.
	ch := newRig1414(t).ch
	for project, want := range map[string]bool{"alpha": true, "beta": true, "gamma": false} {
		if got := conversation.MayStillRead(ch, "T123/D1#main", "slack:U_alice", project); got != want {
			t.Errorf("list and account: project %q: %v, want %v", project, got, want)
		}
	}
}
