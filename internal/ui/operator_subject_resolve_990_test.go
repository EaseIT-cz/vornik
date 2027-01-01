package ui

// GitHub #990 (GDPR design §4.28.2 items 2 and 3). Found at review (the
// design's as-built read: §4.25.4 left both surfaces unsearched),
// observable at integration (this page): the page proposes operator-profile
// rows and channel sessions, and a confirm links each in its own table.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

func TestSubjectResolve990_ProposesAndLinksProfilesAndSessions(t *testing.T) {
	f, s := fixture477(t)
	f.text.rows = append(f.text.rows,
		persistence.SubjectTextMention{Table: persistence.LinkedTableOperatorProfile, RowID: "op_1", Content: "notes: Jane Doe is my accountant", CreatedAt: "2026-11-03"},
		persistence.SubjectTextMention{Table: persistence.LinkedTableChannelSessions, RowID: "telegram/s1", ProjectID: "p1", Content: `[{"content":"call Jane Doe"}]`, CreatedAt: "2026-11-04"},
	)
	body := resolveDo(s, http.MethodPost, resolvePath(resolveReq), searchForm(), withAuthOff).Body.String()
	for _, want := range []string{`name="profile:op_1"`, `name="session:telegram/s1"`, "operator profile", "chat session"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	form := searchForm()
	form.Set("action", "apply")
	form.Set("profile:op_1", "confirm")
	form.Set("session:telegram/s1", "confirm")
	if rec := resolveDo(s, http.MethodPost, resolvePath(resolveReq), form, withAuthOff); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d", rec.Code)
	}
	got := map[string]datasubject.LinkableTable{}
	for _, l := range f.links.added {
		got[l.RowID] = l.Table
	}
	if got["op_1"] != datasubject.TableOperatorProfile || got["telegram/s1"] != datasubject.TableChannelSessions {
		t.Fatalf("links %+v", got)
	}
}

// GitHub #1398: confirming a web chat that named the subject removed what
// another person wrote in it. The page says whose chat it is and what a confirm
// does, and offers none when that cannot be read.
func TestSubjectResolve1398_SaysWhoseConversationItIs(t *testing.T) {
	for _, c := range []struct {
		name    string
		owner   datasubject.ChatOwner
		err     error
		want    string
		confirm bool
	}{
		{"somebody else", datasubject.ChatOwner{Kind: "webchat", Ownership: datasubject.ChatOwnedByOther, AccountID: "u_bob", Name: "Bob Example"}, nil,
			"The web chat of Bob Example (account u_bob): an erasure masks this person in it and removes no message.", true},
		{"her own", datasubject.ChatOwner{Kind: "webchat", Ownership: datasubject.ChatOwnedBySubject}, nil, "This person&#39;s own web chat", true},
		{"not recorded", datasubject.ChatOwner{Kind: "webchat", Ownership: datasubject.ChatOwnerUnknown}, nil, "was not recorded", true},
		{"somebody else, on Telegram", datasubject.ChatOwner{Kind: "telegram", Ownership: datasubject.ChatOwnedByOther, AccountID: "u_bob", Name: "Bob Example"}, nil,
			"The private chat of Bob Example (account u_bob): an erasure masks this person in it and removes no message.", true},
		{"a number no account has, on Telegram", datasubject.ChatOwner{Kind: "telegram", Ownership: datasubject.ChatOwnedByOther}, nil,
			"This private chat belongs to a Telegram number that no account has and that is not the one recorded for this person.", true},
		{"a user id no account has, on Slack", datasubject.ChatOwner{Kind: "slack", Ownership: datasubject.ChatOwnedByOther}, nil,
			"vornikctl subject identify &lt;subject-id&gt; --kind channel --value slack:&lt;user id&gt;", true},
		{"no proven owner, on Telegram", datasubject.ChatOwner{Kind: "telegram"}, nil, "an erasure deletes all of it, with what other people wrote", true},
		{"not readable", datasubject.ChatOwner{}, errors.New("no database"), "could not be read", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, s := fixture477(t)
			f.links.owner, f.links.ownerErr = c.owner, c.err
			f.text.rows = append(f.text.rows, persistence.SubjectTextMention{Table: persistence.LinkedTableChannelSessions,
				RowID: "webchat/member:s1", Content: `[{"content":"call Jane Doe"}]`})
			body := resolveDo(s, http.MethodPost, resolvePath(resolveReq), searchForm(), withAuthOff).Body.String()
			if !strings.Contains(body, c.want) || strings.Contains(body, `name="session:webchat/member:s1" value="confirm"`) != c.confirm {
				t.Errorf("want %q and confirm=%v on the page", c.want, c.confirm)
			}
		})
	}
}

// fakeUnlinkable adds the audit-table listing to the fake search.
type fakeUnlinkable struct {
	fakeTextDocs
	rows []persistence.UnlinkableMention
}

func (f fakeUnlinkable) FindUnlinkableMentions(_ context.Context, _, _ string, _ int) ([]persistence.UnlinkableMention, error) {
	return f.rows, nil
}

// GitHub #990 (GDPR design §4.28.2 item 4): recall queries and autonomy
// decisions that name the subject are listed by id, never offered as a
// confirm, with how they are removed.
func TestSubjectResolve990_ListsTheUnlinkableAuditRows(t *testing.T) {
	f := newResolveFixture()
	text := fakeUnlinkable{fakeTextDocs: fakeTextDocs{fakeTextSearch: f.text}, rows: []persistence.UnlinkableMention{
		{Table: persistence.UnlinkableRecallQueries, RowID: "mra_1", ProjectID: "p1"},
		{Table: persistence.UnlinkableAutonomyDecisions, RowID: "ae_1", ProjectID: "p1"},
	}}
	s := NewServer(
		WithRegulatoryLedgers(f.reqs, nil, nil, f.audit),
		WithSubjectResolution(f.kg, f.links, text, f.screen),
		WithOperatorCapability(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-operator"}}),
	)
	body := resolveDo(s, http.MethodPost, resolvePath(resolveReq), searchForm(), withAuthOff).Body.String()
	for _, want := range []string{"mra_1", "ae_1", "recall query", "autonomy decision", "not linkable"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `name="recall:mra_1"`) || strings.Contains(body, `:mra_1"`) {
		t.Error("an unlinkable row is offered as a decision")
	}
}
