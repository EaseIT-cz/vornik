package companionevents

import (
	"testing"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/persistence"
)

// Design section E (GitHub #1115 stage 3): a key of project A never receives
// an event of project B, a key of one namespace never another namespace's,
// and a kind the subscription did not name is never sent. Found at: design
// review (fe10 finding 2, ab2f N4); tested at unit, the level of the rule.
func TestVisible1115_Reach(t *testing.T) {
	keyA := &persistence.APIKey{ID: "k-a", ProjectID: agentns.ID("alpha", "home"), AgentAdmin: true, AgentNamespace: "alpha"}
	all := Kinds
	cases := []struct {
		name string
		ev   persistence.CompanionEvent
		want bool
	}{
		{"own namespace approval", persistence.CompanionEvent{Kind: KindApproval, Namespace: "alpha"}, true},
		{"other namespace approval", persistence.CompanionEvent{Kind: KindApproval, Namespace: "beta"}, false},
		{"approval with no namespace", persistence.CompanionEvent{Kind: KindApproval}, false},
		{"own namespace credential", persistence.CompanionEvent{Kind: KindCredential, Namespace: "alpha"}, true},
		{"other namespace credential", persistence.CompanionEvent{Kind: KindCredential, Namespace: "beta"}, false},
		{"own namespace project run", persistence.CompanionEvent{Kind: KindRun, ProjectID: agentns.ID("alpha", "mail")}, true},
		{"other namespace project run", persistence.CompanionEvent{Kind: KindRun, ProjectID: agentns.ID("beta", "mail")}, false},
		{"operator project action", persistence.CompanionEvent{Kind: KindAction, ProjectID: "dev-project"}, false},
		{"other namespace inbox", persistence.CompanionEvent{Kind: KindInbox, ProjectID: agentns.ID("beta", "home")}, false},
		{"own home connection", persistence.CompanionEvent{Kind: KindConnection, ProjectID: agentns.ID("alpha", "home")}, true},
		{"connection with no project", persistence.CompanionEvent{Kind: KindConnection}, false},
		{"run with only a namespace", persistence.CompanionEvent{Kind: KindRun, Namespace: "alpha"}, false},
	}
	for _, c := range cases {
		if got := Visible(c.ev, all, keyA); got != c.want {
			t.Errorf("%s: Visible = %v, want %v", c.name, got, c.want)
		}
	}
	// An ordinary key of project B sees nothing of project A.
	keyB := &persistence.APIKey{ID: "k-b", ProjectID: "proj-b"}
	if Visible(persistence.CompanionEvent{Kind: KindRun, ProjectID: "proj-a"}, all, keyB) {
		t.Error("a project-B key sees a project-A run")
	}
	if !Visible(persistence.CompanionEvent{Kind: KindRun, ProjectID: "proj-b"}, all, keyB) {
		t.Error("a project-B key does not see its own run")
	}
	if Visible(persistence.CompanionEvent{Kind: KindApproval, Namespace: ""}, all, keyB) {
		t.Error("a key with no namespace sees an approval with none")
	}
}

func TestVisible1115_UnsubscribedKindNeverSent(t *testing.T) {
	key := &persistence.APIKey{ProjectID: agentns.ID("alpha", "home"), AgentAdmin: true, AgentNamespace: "alpha"}
	for _, kind := range Kinds {
		ev := persistence.CompanionEvent{Kind: kind, Namespace: "alpha", ProjectID: agentns.ID("alpha", "home")}
		var others []string
		for _, k := range Kinds {
			if k != kind {
				others = append(others, k)
			}
		}
		if Visible(ev, others, key) {
			t.Errorf("%s sent to a subscription without it", kind)
		}
		if !Visible(ev, []string{kind}, key) {
			t.Errorf("%s not sent to a subscription with it", kind)
		}
	}
}

func TestNormalizeKinds1115(t *testing.T) {
	got, err := NormalizeKinds([]string{"run", "approval", "run"})
	if err != nil || len(got) != 2 || got[0] != "approval" || got[1] != "run" {
		t.Fatalf("NormalizeKinds = %v, %v", got, err)
	}
	for _, bad := range [][]string{nil, {}, {"gap"}, {"run", "Run"}} {
		if _, err := NormalizeKinds(bad); err == nil {
			t.Errorf("NormalizeKinds(%v) accepted", bad)
		}
	}
}
