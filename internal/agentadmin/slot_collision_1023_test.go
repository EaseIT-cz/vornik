package agentadmin

import (
	"strings"
	"testing"
)

// GitHub #1023 item 7 (the 2026.12.2 audit, review 6d10 F3): rule C2 (design
// §22.2.3) keeps two OAuth connections of a project off one sign-in slot, and
// an OAuth API is one: add_api now checks the slot too, so request_credential
// cannot name the wrong integration. A static API does not use the slot.
func TestAddAPI_AnOAuthAPICannotShareASignInSlot1023(t *testing.T) {
	tr := accountTree(t)
	tr.apply(tr.render(VerbAddMCPServer, AddMCPServerInput{Project: "comms", Name: "cal-work", URL: "https://cal.example/mcp", Auth: MCPAuthInput{Mode: "oauth"}}))

	in := withingsInput()
	in.Project, in.Name = "comms", "cal_work"
	c := tr.render(VerbAddAPI, in)
	if c.Class != Refused || !strings.Contains(c.Reason, `would share the sign-in OAUTH_CAL_WORK with "cal-work"`) {
		t.Fatalf("an OAuth API on an OAuth server's slot: %s %q", c.Class, c.Reason)
	}

	static := fioAPI()
	static.Project, static.Name = "comms", "cal_work"
	if c := tr.render(VerbAddAPI, static); c.Class == Refused {
		t.Fatalf("a static API was refused for a slot it does not use: %s", c.Reason)
	}
}
