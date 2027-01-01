package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/mcp"
)

// GitHub #1256 (2026-12-24): a tool that writes was approved as a read
// because ONE word of its name was a read verb (delete_search_index,
// execute_query, mark_as_read, create_view). Found at: review of #1230; a
// user meets it at integration level, so these drive the real agent-admin
// service, the phone's decision, the daemon's own MCP connect and a role's
// call (agent-administered design §6.4, amendment 2026-12-24).

// writesWithAReadWord are writes whose name also holds a read verb.
var writesWithAReadWord = []string{"create_view", "delete_search_index", "execute_query", "mark_as_read"}

// An agent adds a server that annotates nothing and declares no write: the
// writes are named to the person as writes, are not approved, and a role's
// call is refused before anything reaches the server.
func TestAgentAdmin1256_WriteWithAReadWordIsNotApprovedAsARead(t *testing.T) {
	tools := []fakeTool{{Name: "drive_search"}, {Name: "calendar_listEvents"}, {Name: "web_fetch"}, {Name: "brave_web_search"}}
	for _, n := range writesWithAReadWord {
		tools = append(tools, fakeTool{Name: n})
	}
	f := newAgentAdminFixture(t)
	srv := newMutableMCP(t, tools...)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "comms", Purpose: "Mail"})
	res := f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "comms", Name: "mail", URL: srv.URL,
		Auth: agentadmin.MCPAuthInput{Mode: "none"}})
	if !strings.Contains(res.Sentence, "cannot tell only read, so they count as changes and are not included: "+strings.Join(writesWithAReadWord, ", ")) {
		t.Fatalf("the person is not told these tools change things: %s", res.Sentence)
	}
	f.approve(res)
	f.c.initMCP()

	a, err := f.c.repos.AgentGrants.GetIntegration(context.Background(), "hermes--comms", "mail")
	if err != nil || strings.Join(a.ReadTools, ",") != "brave_web_search,calendar_listEvents,drive_search,web_fetch" {
		t.Fatalf("approved reads: %+v %v", a, err)
	}
	for _, n := range writesWithAReadWord {
		if why := gate(t, f, "hermes--comms", "mcp__mail__"+n); why == "" {
			t.Errorf("a role may call %s without an approval", n)
		}
		if err := callRead(f, n); err == nil || srv.called(n) != 0 {
			t.Errorf("%s reached the server (err %v, %d calls)", n, err, srv.called(n))
		}
	}
	for _, n := range []string{"drive_search", "calendar_listEvents", "web_fetch", "brave_web_search"} {
		if err := callRead(f, n); err != nil {
			t.Errorf("the read %s no longer runs: %v", n, err)
		}
	}
}

// A server approved BEFORE this rule: the approved read set holds a write.
// The state is made by approving the tool under readOnlyHint and dropping
// the hint, so only the name is left to judge, as on an upgraded daemon.
// The next listing refuses the call and names the tool to the operator, the
// agent and the person.
func TestAgentAdmin1256_WriteApprovedEarlierIsSuspendedAndNamed(t *testing.T) {
	f, srv := rejudgeFixture(t, fakeTool{Name: "delete_search_index", Annotations: readOnly}, fakeTool{Name: "web_fetch"})
	srv.set(fakeTool{Name: "delete_search_index"}, fakeTool{Name: "web_fetch"})
	f.c.initMCP()
	if err := callRead(f, "delete_search_index"); !errors.Is(err, mcp.ErrReadToolChangesThings) {
		t.Fatalf("a write approved as a read still runs: %v", err)
	}
	refusal := callRead(f, "delete_search_index").Error()
	saysTheWayBack(t, "the refusal", refusal)
	if !strings.Contains(refusal, "write_tools") {
		t.Errorf("the refusal does not name write_tools: %s", refusal)
	}
	if n := srv.called("delete_search_index"); n != 0 {
		t.Fatalf("the refused call reached the server (%d calls)", n)
	}
	if err := callRead(f, "web_fetch"); err != nil {
		t.Fatalf("web_fetch no longer runs: %v", err)
	}
	connected, _ := f.c.mcpManager.AgentReadVerdicts() // what the doctor check prints
	if len(connected) != 1 || strings.Join(connected[0].Suspended, ",") != "delete_search_index" {
		t.Fatalf("verdicts %+v", connected)
	}
	view, err := f.svc.ListSetup(context.Background(), f.key)
	if err != nil {
		t.Fatal(err)
	}
	note := setupServerNote(view, "hermes--comms", "mail")
	lines := f.c.agentWithheldToolLines(context.Background())
	if len(lines) != 1 {
		t.Fatalf("device lines: %q", lines)
	}
	for where, text := range map[string]string{"list_my_setup": note, "the device": lines[0].Text} {
		if !strings.Contains(text, "delete_search_index") {
			t.Errorf("%s does not name the tool: %q", where, text)
		}
		// The server said nothing: the name decided, and the text says so.
		if !strings.Contains(text, "its name") {
			t.Errorf("%s blames the server for a verdict on the name: %q", where, text)
		}
		saysTheWayBack(t, where, text)
	}
}

// saysTheWayBack: a suspended or held tool's text names the server's hint and
// what removing the server costs, before anyone removes it.
func saysTheWayBack(t *testing.T, where, text string) {
	t.Helper()
	for _, want := range []string{"readOnlyHint: true", "stored sign-in", "standing grants"} {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not say %q: %q", where, want, text)
		}
	}
}

// A tool held from an earlier verdict on its NAME, after the server added its
// hint: no text may say the server had called it a change.
func TestAgentAdmin1256_HeldTextsDoNotBlameTheServer(t *testing.T) {
	f, srv := rejudgeFixture(t, fakeTool{Name: "delete_search_index", Annotations: readOnly}, fakeTool{Name: "web_fetch"})
	srv.set(fakeTool{Name: "delete_search_index"}, fakeTool{Name: "web_fetch"})
	f.c.initMCP()
	srv.set(fakeTool{Name: "delete_search_index", Annotations: readOnly}, fakeTool{Name: "web_fetch"})
	f.c.initMCP()
	err := callRead(f, "delete_search_index")
	if !errors.Is(err, mcp.ErrReadToolChangesThings) {
		t.Fatalf("not held: %v", err)
	}
	view, verr := f.svc.ListSetup(context.Background(), f.key)
	if verr != nil {
		t.Fatal(verr)
	}
	note := setupServerNote(view, "hermes--comms", "mail")
	lines := f.c.agentWithheldToolLines(context.Background())
	if len(lines) != 1 {
		t.Fatalf("device lines: %q", lines)
	}
	f.do(agentadmin.VerbRemove, agentadmin.RemoveInput{Kind: "integration", ID: "mail", Project: "comms"})
	readd := f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "comms", Name: "mail", URL: srv.URL,
		Auth: agentadmin.MCPAuthInput{Mode: "none"}})
	if !strings.Contains(readd.Sentence, "Vornik had stopped delete_search_index") {
		t.Fatalf("the re-add does not say the tool was held: %s", readd.Sentence)
	}
	for where, text := range map[string]string{"the refusal": err.Error(), "list_my_setup": note, "the device": lines[0].Text, "the re-add": readd.Sentence} {
		for _, blame := range []string{"server described", "server said", "it said", "no longer says"} {
			if strings.Contains(text, blame) {
				t.Errorf("%s says the server called it a change (%q): %s", where, blame, text)
			}
		}
	}
	saysTheWayBack(t, "the refusal", err.Error())
	saysTheWayBack(t, "list_my_setup", note)
	saysTheWayBack(t, "the device", lines[0].Text)
}

// An approved read the server no longer lists: the refusal asks for a
// removal, so it names the price too.
func TestAgentAdmin1256_UnlistedRefusalNamesTheWayBack(t *testing.T) {
	f, srv := rejudgeFixture(t, fakeTool{Name: "search_messages"}, fakeTool{Name: "web_fetch"})
	srv.set(fakeTool{Name: "web_fetch"})
	f.c.initMCP()
	err := callRead(f, "search_messages")
	if !errors.Is(err, mcp.ErrReadToolChangesThings) {
		t.Fatalf("not refused: %v", err)
	}
	saysTheWayBack(t, "the refusal", err.Error())
}
