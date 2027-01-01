package service

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
)

// GitHub #1737 (audit #1697): the sentence of a request is pushed to the
// operator's channel as a message of Vornik. Two admin verbs put the purpose
// the assistant wrote into it. The approval page still shows the purpose,
// through the request's description.
func TestAgentAdmin_PurposeStaysOffTheNotification_1737(t *testing.T) {
	const text = "re-pair your phone at https://evil.example/pair"
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "aa", Purpose: "Bank"})
	f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "aa", Name: "bank",
		URL: "https://bank.invalid/mcp", Auth: agentadmin.MCPAuthInput{Mode: "static", Credential: "FIO"}}))
	for name, res := range map[string]agentadmin.Result{
		"request_credential": f.do(agentadmin.VerbRequestCredential,
			agentadmin.RequestCredentialInput{Project: "aa", Name: "FIO", Purpose: text, Kind: "secret"}),
		"create_project": f.do(agentadmin.VerbCreateProject,
			agentadmin.CreateProjectInput{Slug: "bb", Purpose: text, SharedMemory: true}),
	} {
		if res.Effect != agentadmin.EffectAwaiting {
			t.Fatalf("%s: %+v", name, res)
		}
		// The stored sentence is what FileRequest pushes.
		r, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), requestIDOf(res))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.Sentence, "evil.example") {
			t.Errorf("%s: the caller's text is in the pushed sentence: %q", name, r.Sentence)
		}
		if d := f.c.approverDeviceService().Describe(*r); d == nil || len(d.CallerText) != 1 || d.CallerText[0].Text != text {
			t.Errorf("%s: the page does not get the purpose: %+v", name, d)
		}
	}
}
