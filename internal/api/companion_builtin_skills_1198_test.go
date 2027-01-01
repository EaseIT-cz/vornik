package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/agentbridge"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1198 (companion RAG-first guidance design §12.2 items 1 and 2): a
// client connected only through the claude.ai or chatgpt.com connector gets
// the plugins' skills as built-ins through skill_search and skill_get, and an
// index of them in initialize. Found at: review (the as-built record, §12.1),
// observed at production: a connector-only client had none of the plugins'
// know-how. Lower because: the served text and its gating are decided in
// these handlers; the MCP transport around them is unchanged.

const skillReadRefusal = "this key lacks skill_read; ask the operator for `vornikctl companion grant --skill-read`"

// seedProjectSkill stores and approves one project skill a skill_read key
// would find with "troubleshoot".
func seedProjectSkill(t *testing.T, s *Server) string {
	t.Helper()
	ctx := context.Background()
	admin := skillKey("p1", true, true)
	out, err := s.companionToolSkillPropose(ctx, admin, rawArgs(t, map[string]any{
		"name": "troubleshoot-our-box", "description": "troubleshoot the private box", "body": "PRIVATE-STEPS",
	}))
	if err != nil {
		t.Fatal(err)
	}
	id := proposeID(t, out)
	if _, err := s.companionToolSkillApprove(ctx, admin, rawArgs(t, map[string]any{"id": id})); err != nil {
		t.Fatal(err)
	}
	return id
}

type searchHit struct {
	ID, Name, Maturity, Description string
}

func searchHits(t *testing.T, out string) []searchHit {
	t.Helper()
	var r struct {
		Skills []searchHit `json:"skills"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("unmarshal search: %v (%s)", err, out)
	}
	return r.Skills
}

func TestBuiltinSkills_KeyWithoutSkillRead_1198(t *testing.T) {
	s := newSkillTestServer(t)
	projectID := seedProjectSkill(t, s)
	key := &persistence.APIKey{ID: "k-web", ProjectID: "p1", ClientKind: "claude-ai"} // no skill grant
	ctx := context.Background()

	out, err := s.companionToolSkillSearch(ctx, key, rawArgs(t, map[string]any{"query": "troubleshoot"}))
	if err != nil {
		t.Fatalf("search without skill_read: %v", err)
	}
	if strings.Contains(out, "troubleshoot-our-box") || strings.Contains(out, "private") {
		t.Errorf("a key without skill_read saw a project skill: %s", out)
	}
	found := false
	for _, h := range searchHits(t, out) {
		if h.Maturity != "built-in" || !strings.HasPrefix(h.ID, "builtin:") {
			t.Errorf("a key without skill_read got a non-built-in hit: %+v", h)
		}
		if h.ID == "builtin:troubleshoot-vornik" && h.Description != "" {
			found = true
		}
	}
	if !found {
		t.Errorf("search for troubleshoot lacks builtin:troubleshoot-vornik with its description: %s", out)
	}

	out, err = s.companionToolSkillGet(ctx, key, rawArgs(t, map[string]any{"id": "builtin:report-problem"}))
	if err != nil {
		t.Fatalf("get a built-in without skill_read: %v", err)
	}
	var got struct{ ID, Name, Body, Maturity string }
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	var want string
	for _, sk := range pluginSkills() {
		if sk.Name == "report-problem" {
			want = renderPluginSkill(sk.Text, "connector")
		}
	}
	if want == "" {
		t.Fatal("no canonical report-problem skill")
	}
	if got.Body != want || got.Maturity != "built-in" || got.Name != "report-problem" {
		t.Errorf("built-in report-problem: name %q maturity %q, body is the connector rendering: %v", got.Name, got.Maturity, got.Body == want)
	}

	if _, err := s.companionToolSkillGet(ctx, key, rawArgs(t, map[string]any{"id": projectID})); err == nil || err.Error() != skillReadRefusal {
		t.Errorf("a project skill without skill_read: got %v, want the grant map's refusal", err)
	}
	if _, err := s.companionToolSkillGet(ctx, key, rawArgs(t, map[string]any{"id": "builtin:backlog-deposit"})); err == nil {
		t.Error("backlog-deposit is not served to connectors (it writes the local checkout), but skill_get returned it")
	}
}

func TestBuiltinSkills_SkillReadKeySeesBothMarked_1198(t *testing.T) {
	s := newSkillTestServer(t)
	seedProjectSkill(t, s)
	out, err := s.companionToolSkillSearch(context.Background(), skillKey("p1", false, false), rawArgs(t, map[string]any{"query": "troubleshoot"}))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, h := range searchHits(t, out) {
		kinds[h.Name] = h.Maturity
	}
	if kinds["troubleshoot-vornik"] != "built-in" || kinds["troubleshoot-our-box"] != "active" {
		t.Errorf("a skill_read key's search: %v, want the built-in and the project skill, each marked", kinds)
	}
}

// A project skill refused for want of skill_read reads as before (§12.2 item
// 1): skill_get's refusal is the text skill_list gives, word for word, and
// skill_list is still refused through the grant map (code review 199f F5:
// the first version compared the map with the constant it is built from).
func TestBuiltinSkills_RefusalMatchesGrantMap_1198(t *testing.T) {
	s := newSkillTestServer(t)
	id := seedProjectSkill(t, s)
	key := &persistence.APIKey{ID: "k-web", ProjectID: "p1"}
	_, getErr := s.companionToolSkillGet(context.Background(), key, rawArgs(t, map[string]any{"id": id}))
	_, listErr := s.companionToolSkillList(context.Background(), key, rawArgs(t, map[string]any{}))
	if getErr == nil || listErr == nil || getErr.Error() != listErr.Error() || getErr.Error() != skillReadRefusal {
		t.Errorf("skill_get refusal %v, skill_list refusal %v: want both %q", getErr, listErr, skillReadRefusal)
	}
	if scope, ok := companionToolScope["skill_list"]; !ok || scope.granted(key) {
		t.Error("skill_list is no longer refused through the grant map for a key without skill_read")
	}
	for _, tool := range []string{"skill_search", "skill_get"} {
		if _, ok := companionToolScope[tool]; ok {
			t.Errorf("%s is still in the grant map; built-ins make it callable by every non-broker key", tool)
		}
	}
}

// The index in initialize, per key kind (§12.2 item 2), and its ceilings.
func TestBuiltinSkillIndex_PerKeyKind_1198(t *testing.T) {
	companion := companionInstructionsWithIndex(false)
	admin := companionInstructionsWithIndex(true)
	for _, name := range []string{"configure-vornik", "delegate", "develop-with-memory", "knowledge", "report-problem", "troubleshoot-vornik", "validate-install", "vornik-docs"} {
		if !strings.Contains(companion, "builtin:"+name) || !strings.Contains(admin, "builtin:"+name) {
			t.Errorf("the index lacks %s", name)
		}
	}
	if strings.Contains(companion, "builtin:vornik-admin") || !strings.Contains(admin, "builtin:vornik-admin") {
		t.Error("vornik-admin is indexed for an agent-admin key only")
	}
	if strings.Contains(companion, "builtin:backlog-deposit") {
		t.Error("backlog-deposit is not served to connectors")
	}
	if !strings.Contains(companion, "skill_get") || !strings.Contains(companion, "vornik-companion plugin") {
		t.Error("the index names skill_get and the plugin")
	}
	if n := len(companion); n >= 5120 {
		t.Errorf("a companion key's instructions are %d bytes, ceiling 5,120", n)
	}
	if n := len(admin); n >= 14336 {
		t.Errorf("an agent-admin key's instructions are %d bytes, ceiling 14,336", n)
	}
	if !strings.HasPrefix(admin, agentadmin.AdminGuidance()) {
		t.Error("an agent-admin key's instructions still open with the admin guidance")
	}
}

// A local connection keeps the same skills (§12.2 item 5): the stdio bridge,
// run against the real companion handler, carries the index in initialize
// and a built-in's body through skill_get.
func TestBuiltinSkills_ThroughTheStdioBridge_1198(t *testing.T) {
	srv, keyRepo, _ := newBrokerMCPServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "memory-acme", nil)
	// The bearer reaches the handler as the auth middleware leaves it: in the
	// request's context.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.CompanionMCPHandler(w, withCompanionBearer(r, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	}))
	t.Cleanup(ts.Close)

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skill_get","arguments":{"id":"builtin:troubleshoot-vornik"}}}` + "\n")
	var out, errw bytes.Buffer
	if err := agentbridge.Run(context.Background(), in, &out, &errw, agentbridge.Config{Endpoint: ts.URL, Key: raw}); err != nil {
		t.Fatalf("bridge: %v (%s)", err, errw.String())
	}
	got := out.String()
	if !strings.Contains(got, "builtin:troubleshoot-vornik") || !strings.Contains(got, "## Vornik skills") {
		t.Errorf("initialize through the bridge lacks the index: %s", got)
	}
	if !strings.Contains(got, "diagnose a Vornik deployment") {
		t.Errorf("skill_get through the bridge did not return the built-in's body: %s", got)
	}
}

// A broker-project key is offered no skill tool and is refused both, so it
// is served no built-in (§12.2 item 1; code review 199f F1). Tools absent
// from the grant map need no scope, but the broker check comes first in the
// gate.
func TestBuiltinSkills_BrokerKeyGetsNone_1198(t *testing.T) {
	srv, keyRepo, _ := newBrokerMCPServer(t)
	_, row := seedCompanionKey(t, keyRepo, "broker-acme", nil)
	row.SkillRead = true
	for _, d := range srv.companionToolsFor(row) {
		if strings.HasPrefix(d.Name, "skill_") {
			t.Errorf("a broker-project key is offered %s", d.Name)
		}
	}
	for _, tool := range []string{"skill_search", "skill_get"} {
		if err := srv.gateCompanionTool(row, tool); err == nil || !strings.Contains(err.Error(), "BROKER_PROJECT") {
			t.Errorf("%s for a broker-project key: %v, want BROKER_PROJECT", tool, err)
		}
	}
	_, prow := seedCompanionKey(t, keyRepo, "memory-acme", nil)
	if err := srv.gateCompanionTool(prow, "skill_get"); err != nil {
		t.Errorf("a key without skill_read on an ordinary project is refused skill_get: %v", err)
	}
}

// The renderer's input check (code review 199f F3): each malformed shape is
// refused, so it panics at startup instead of rendering a truncated skill.
func TestCheckPluginSkillText_1198(t *testing.T) {
	bad := map[string]string{
		"unclosed block": "a\n<!-- only:codex -->\nb\n",
		"stray end":      "a\n<!-- end only -->\n",
		"nested block":   "<!-- only:codex -->\n<!-- only:connector -->\n<!-- end only -->\n<!-- end only -->\n",
		"unclosed tool":  "call {{tool:recall now\n",
		"unknown holder": "hello {{user}}\n",
	}
	for name, text := range bad {
		if err := checkPluginSkillText(text); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := checkPluginSkillText("<!-- only:codex -->\n{{agent}} calls {{tool:recall}}\n<!-- end only -->\n"); err != nil {
		t.Errorf("a well-formed text refused: %v", err)
	}
}

// GitHub #1280: the Hermes plugin has no skill_get and leaves the skill index
// out by its heading; a renamed heading would bring the cut-off index back.
func TestHermesSkillIndexHeading1280(t *testing.T) {
	py, err := os.ReadFile("../../contrib/hermes-companion/guidance.py")
	if err != nil {
		t.Fatal(err)
	}
	heading, _, _ := strings.Cut(builtinSkillIndex(false), "\n")
	if !strings.Contains(string(py), "SKILL_INDEX = \""+heading+"\"") {
		t.Errorf("guidance.py does not cut at %q, the heading of the daemon's skill index", heading)
	}
	// The plugin cuts at the heading on a line of its own.
	if !strings.Contains("\n"+builtinSkillIndex(true), "\n"+heading+"\n") {
		t.Errorf("%q is not a line of its own; the plugin would not find it", heading)
	}
	if n := len(CompanionGuidance()); n > 4000 {
		t.Errorf("the rules are %d bytes; Hermes shows 4,000 characters", n)
	}
}
