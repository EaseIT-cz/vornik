package agentadmin

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1705 (audit #1697): a schedule's push could name the credential of
// a connected service, and the approval said only when no bearer is sent. An
// assistant that a web page had steered could have a stored key sent to an
// address it chose.
func TestScheduleNotifyRefusesAConnectionsCredential_1705(t *testing.T) {
	tr := scheduleTree(t)
	tr.apply(addServer(tr, "finance", "github", "https://mcp.example/mcp", "GITHUB_TOKEN", &AccountInput{Label: "work"}))
	tr.apply(tr.render(VerbAddMCPServer, AddMCPServerInput{Project: "finance", Name: "cal", URL: "https://cal.example/mcp", Auth: MCPAuthInput{Mode: "oauth"}}))
	for _, name := range []string{"GITHUB_TOKEN", "OAUTH_CAL"} {
		c := scheduledWF(tr, notifySchedule1114("https://hooks.example/h", name))
		if c.Class != Refused || !strings.Contains(c.Reason, "belongs to the connection") {
			t.Errorf("%s: %v %q", name, c.Class, c.Reason)
		}
	}
	// A credential of its own is what a push is for.
	push := scheduledWF(tr, notifySchedule1114("https://hooks.example/h", "HOOK"))
	tr.mustClass(push, Widening)
	tr.apply(push)
	// The other order: a connection may not take the push's name, whatever
	// its label is.
	c := addServer(tr, "finance", "bank", "https://bank.example/mcp", "HOOK", nil)
	if c.Class != Refused || !strings.Contains(c.Reason, "already sent with the push token of workflow") {
		t.Errorf("a connection naming the push's credential: %v %q", c.Class, c.Reason)
	}
	// Defining the same schedule again still works.
	tr.mustClass(scheduledWF(tr, notifySchedule1114("https://hooks.example/h", "HOOK")), Inert)
}

// An OAuth client secret of a REST API is a connection's credential too.
func TestScheduleNotifyRefusesAnAPIsClientSecret_1705(t *testing.T) {
	st := &State{Namespace: "hermes", Projects: map[string]*ProjectState{"hermes--finance": {ID: "hermes--finance",
		APIs: []APIState{{Name: "scale", AuthRef: "secret://hermes/SCALE_KEY", OAuth: &registry.ProjectAPIOAuth{ClientSecretFrom: "secret://hermes/SCALE_SECRET"}}}}}}
	for name, taken := range map[string]bool{"SCALE_KEY": true, "SCALE_SECRET": true, "HOOK": false, "SCALE": false} {
		if got := PushCredentialRefusal(st, name) != ""; got != taken {
			t.Errorf("%s refused = %v, want %v", name, got, taken)
		}
	}
}

func TestScheduleNotifyCredentialNeedsHTTPS_1705(t *testing.T) {
	tr := scheduleTree(t)
	if c := scheduledWF(tr, notifySchedule1114("http://hooks.example/h", "HOOK")); c.Class != Refused || !strings.Contains(c.Reason, "https") {
		t.Errorf("a credential over http: %v %q", c.Class, c.Reason)
	}
	tr.mustClass(scheduledWF(tr, notifySchedule1114("http://hooks.example/h", "")), Widening)
}

// The phone's first text and its reasons name the credential and the host.
func TestPlainSummarySaysThePushCredential_1705(t *testing.T) {
	sig := func(notify string) *Change {
		return &Change{reach: &ReachSignature{Schedule: `{"cron":"0 8 * * *","timezone":"UTC","inputs":{}` + notify + `}`}}
	}
	with := sig(`,"notify":{"url":"https://hooks.example/h?k=v","token_from":"secret://hermes/HOOK"}`)
	const want = "Each run tells hooks.example when it ends or needs you, and sends your stored credential HOOK there."
	if s := workflowSummary(with); !strings.Contains(s, want) {
		t.Errorf("workflow summary: %s", s)
	}
	with.recipe = &Recipe{Title: "Digest", Returns: "a digest"}
	if s := recipeSummary(with); !strings.Contains(s, want) {
		t.Errorf("recipe summary: %s", s)
	}
	if _, reasons := riskOf(&State{}, with); !strings.Contains(strings.Join(reasons, "\n"), "it sends your stored credential HOOK to hooks.example") {
		t.Errorf("reasons: %q", reasons)
	}
	if s := workflowSummary(sig(`,"notify":{"url":"https://hooks.example/h","token_from":""}`)); !strings.Contains(s, "Each run tells hooks.example") || strings.Contains(s, "credential") {
		t.Errorf("without a credential: %s", s)
	}
	if s := workflowSummary(sig("")); strings.Contains(s, "Each run tells") {
		t.Errorf("without a push: %s", s)
	}
}

// A recipe's own credential, new in the same install, is not its push's.
func TestInstallRecipeNotifyRefusesItsOwnCredential_1705(t *testing.T) {
	body := strings.Replace(probeRecipe, "read_tools: [look, peek]}", "read_tools: [look, peek], credential: {name: SRC_KEY, kind: secret}}", 1)
	tr := newTree(t, "hermes")
	tr.r = rendererWith(t, "", map[string]string{"probe": body})
	tr.project("personal")
	for name, refused := range map[string]bool{"SRC_KEY": true, "HOOK": false} {
		in := probeInstall(nil)
		in.Schedule = json.RawMessage(`{"cron":"0 7 * * *","timezone":"UTC","inputs":{"topic":"news"},"notify":{"url":"https://hooks.example/h","credential":"` + name + `"}}`)
		c := tr.render(VerbInstallRecipe, in)
		if got := strings.Contains(c.Reason, "belongs to the connection src"); got != refused {
			t.Errorf("%s: %v %q", name, c.Class, c.Reason)
		}
	}
}
