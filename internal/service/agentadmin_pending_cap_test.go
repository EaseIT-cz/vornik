package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/persistence"
)

// seedPendingRequests writes pending rows for ns. Expired rows keep
// Status pending but expires_at in the past, which ListPending excludes.
func seedPendingRequests(t *testing.T, f *agentAdminFixture, ns string, widening, slots int, expired bool) {
	t.Helper()
	ctx := context.Background()
	expires := time.Now().UTC().Add(approverdevice.RequestTTL)
	if expired {
		expires = time.Now().UTC().Add(-time.Hour)
	}
	i := 0
	for ; i < widening; i++ {
		if err := f.c.repos.ApproverDevices.CreateRequest(ctx, pendingCapSeed(i, ns, persistence.ApprovalKindWideningChange, expires)); err != nil {
			t.Fatalf("seed widening %d: %v", i, err)
		}
	}
	for ; i < widening+slots; i++ {
		if err := f.c.repos.ApproverDevices.CreateRequest(ctx, pendingCapSeed(i, ns, persistence.ApprovalKindCredentialSlot, expires)); err != nil {
			t.Fatalf("seed slot %d: %v", i, err)
		}
	}
}

func pendingCapSeed(i int, ns, kind string, expires time.Time) persistence.AgentApprovalRequestRow {
	return persistence.AgentApprovalRequestRow{
		ID: fmt.Sprintf("apr_cap_%03d", i), Namespace: ns, Kind: kind,
		Sentence: "seeded", Rendered: []byte(`{}`), RenderedSHA256: fmt.Sprintf("h-%03d", i),
		Status: persistence.ApprovalPending, CreatedAt: time.Now().UTC().Add(-time.Minute), ExpiresAt: expires,
	}
}

// countPendingSetupRequests counts the fixture's own namespace.
func countPendingSetupRequests(t *testing.T, f *agentAdminFixture) int {
	const ns = "hermes"
	t.Helper()
	rows, err := f.c.repos.ApproverDevices.ListPending(context.Background(), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Namespace == ns && (r.Kind == persistence.ApprovalKindWideningChange || r.Kind == persistence.ApprovalKindCredentialSlot) {
			n++
		}
	}
	return n
}

func proposalCount(t *testing.T, f *agentAdminFixture) int {
	t.Helper()
	list, err := f.c.repos.Proposals.List(context.Background(), persistence.ProposalListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

func wantCapRefusal(t *testing.T, res agentadmin.Result) {
	t.Helper()
	if res.Effect != agentadmin.EffectRefused || res.Reason == "" {
		t.Fatalf("want cap refusal, got %+v", res)
	}
	if !strings.Contains(res.Reason, "20") {
		t.Fatalf("refusal does not state how many wait: %q", res.Reason)
	}
	if !strings.Contains(strings.ToLower(res.Reason), "answer") && !strings.Contains(strings.ToLower(res.Reason), "decide") {
		t.Fatalf("refusal does not say the person must answer them first: %q", res.Reason)
	}
}

// 20 waiting, mixed kinds, one more widening verb: refused, no proposal,
// no request written.
func TestAgentAdmin_PendingSetupCap_RefusesNextWideningAtLimit(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	seedPendingRequests(t, f, "hermes", 12, 8, false)
	if n := countPendingSetupRequests(t, f); n != 20 {
		t.Fatalf("seeded %d pending, want %d", n, 20)
	}
	before := proposalCount(t, f)
	res := f.do(agentadmin.VerbSetBudget, agentadmin.SetBudgetInput{Project: "finance", MonthlyUSD: 50})
	wantCapRefusal(t, res)
	if got := proposalCount(t, f); got != before {
		t.Fatalf("proposal count %d -> %d: a refusal left a draft behind", before, got)
	}
	if n := countPendingSetupRequests(t, f); n != 20 {
		t.Fatalf("pending count %d, want unchanged %d", n, 20)
	}
}

// Expired requests do not count.
func TestAgentAdmin_PendingSetupCap_ExpiredDoNotCount(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	seedPendingRequests(t, f, "hermes", 10, 10, true)
	res := f.do(agentadmin.VerbSetBudget, agentadmin.SetBudgetInput{Project: "finance", MonthlyUSD: 50})
	if res.Effect != agentadmin.EffectAwaiting {
		t.Fatalf("verb with only expired pending: %+v", res)
	}
}

// Another namespace's 20 do not affect this one.
func TestAgentAdmin_PendingSetupCap_OtherNamespaceNotAffected(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	seedPendingRequests(t, f, "other-ns", 20, 0, false)
	res := f.do(agentadmin.VerbSetBudget, agentadmin.SetBudgetInput{Project: "finance", MonthlyUSD: 50})
	if res.Effect != agentadmin.EffectAwaiting {
		t.Fatalf("verb refused by another namespace's pending: %+v", res)
	}
}

// A change needing no approval still applies at the limit.
func TestAgentAdmin_PendingSetupCap_InertStillAppliesAtLimit(t *testing.T) {
	f := newAgentAdminFixture(t)
	seedPendingRequests(t, f, "hermes", 20, 0, false)
	res := f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	if res.Effect != agentadmin.EffectApplied {
		t.Fatalf("inert verb at cap: %+v", res)
	}
}

// The credential-slot branch is gated too.
func TestAgentAdmin_PendingSetupCap_RefusesNextCredentialSlotAtLimit(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "finance", Name: "bank",
		URL: "https://bank.invalid/mcp", Auth: agentadmin.MCPAuthInput{Mode: "static", Credential: "FIO"}}))
	seedPendingRequests(t, f, "hermes", 0, 20, false)
	res := f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "finance", Name: "FIO", Purpose: "read balances", Kind: "secret"})
	wantCapRefusal(t, res)
	if n := countPendingSetupRequests(t, f); n != 20 {
		t.Fatalf("pending count %d, want unchanged %d", n, 20)
	}
}

// reRender files the replacement for an approved request and is exempt:
// file a genuine widening request, seed the cap, then reRender it. It
// must file a second widening request.
func TestAgentAdmin_PendingSetupCap_ReRenderStillFilesAtLimit(t *testing.T) {
	f := newAgentAdminFixture(t)
	ctx := context.Background()
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	res := f.do(agentadmin.VerbSetBudget, agentadmin.SetBudgetInput{Project: "finance", MonthlyUSD: 50})
	if res.Effect != agentadmin.EffectAwaiting {
		t.Fatalf("seed widening request: %+v", res)
	}
	req, err := f.c.repos.ApproverDevices.GetRequest(ctx, requestIDOf(res))
	if err != nil {
		t.Fatal(err)
	}
	var pl approvalPayload
	if err := json.Unmarshal(req.Rendered, &pl); err != nil {
		t.Fatal(err)
	}
	p, err := f.c.repos.Proposals.GetByID(ctx, pl.ProposalID)
	if err != nil {
		t.Fatal(err)
	}
	seedPendingRequests(t, f, "hermes", 20, 0, false)
	before := countPendingSetupRequests(t, f)
	if _, err := f.svc.reRender(ctx, *req, pl, p); err != nil {
		t.Fatalf("reRender at limit: %v", err)
	}
	if n := countPendingSetupRequests(t, f); n != before+1 {
		t.Fatalf("pending count %d, want %d after exempt reRender", n, before+1)
	}
}

// fileCredentialFollowUps is exempt: drive it with a real server whose
// credential is still missing, at the cap.
func TestAgentAdmin_PendingSetupCap_FileCredentialFollowUpsStillFilesAtLimit(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "finance", Name: "bank",
		URL: "https://bank.invalid/mcp", Auth: agentadmin.MCPAuthInput{Mode: "static", Credential: "FIO"}}))
	seedPendingRequests(t, f, "hermes", 20, 0, false)
	before := countPendingSetupRequests(t, f)
	f.svc.fileCredentialFollowUps(context.Background(), persistence.AgentApprovalRequestRow{ID: "apr_cap_exempt", Namespace: "hermes"},
		[]agentadmin.CredentialFollowUp{{Project: "hermes--finance", Name: "FIO", Kind: "secret", Purpose: "read balances"}})
	if n := countPendingSetupRequests(t, f); n != before+1 {
		t.Fatalf("pending count %d, want %d after exempt follow-up", n, before+1)
	}
}

// fileStoredRecipeCredentialTools is exempt: with the credential stored
// and the server read-pending, it files the tools approval at the cap.
func TestAgentAdmin_PendingSetupCap_FileStoredRecipeCredentialToolsStillFilesAtLimit(t *testing.T) {
	f := newAgentAdminFixture(t)
	ctx := context.Background()
	bank := newReadOnlyFakeMCP(t, "Bearer "+credCanary, "balance", "statement")
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "finance", Name: "bank",
		URL: bank.srv.URL, Auth: agentadmin.MCPAuthInput{Mode: "static", Credential: "FIO"}}))
	slotRes := f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "finance", Name: "FIO", Purpose: "read balances", Kind: "secret"})
	slot, err := f.c.repos.ApproverDevices.GetRequest(ctx, requestIDOf(slotRes))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.enterCredential(ctx, f.device, *slot, slot.RenderedSHA256, []byte(credCanary)); err != nil {
		t.Fatal(err)
	}
	tools := pendingToolsRequest(t, f) // wait for the detached tools listing
	if err := f.c.approverDeviceService().Decide(ctx, f.device, tools.ID, tools.RenderedSHA256, true); err != nil {
		t.Fatal(err)
	}
	server2 := newReadOnlyFakeMCP(t, "Bearer "+credCanary, "balance", "statement")
	f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "finance", Name: "bank2",
		URL: server2.srv.URL, Auth: agentadmin.MCPAuthInput{Mode: "static", Credential: "FIO"}}))
	seedPendingRequests(t, f, "hermes", 20, 0, false)
	before := countPendingSetupRequests(t, f)
	f.svc.fileStoredRecipeCredentialTools(ctx, "hermes", []agentadmin.CredentialFollowUp{
		{Project: "hermes--finance", Name: "FIO", Kind: "secret", Purpose: "read balances"},
	})
	if n := countPendingSetupRequests(t, f); n != before+1 {
		t.Fatalf("pending count %d, want %d after exempt stored-recipe tools", n, before+1)
	}
}

// A ListPending failure refuses rather than silently filing.
func TestAgentAdmin_PendingSetupCap_ListPendingErrorRefuses(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	f.svc.requests = failingPendingRepo{f.svc.requests}
	// The assistant learns that the count failed, not the database's own words.
	if why := f.svc.pendingSetupCapRefusal(context.Background(), "hermes"); !strings.Contains(why, "could not be counted") || strings.Contains(why, "boom") {
		t.Fatalf("cap check did not refuse while the pending set is unreadable: %q", why)
	}
}

var errPendingListBoom = errors.New("boom listing pending")

type failingPendingRepo struct {
	persistence.ApproverDeviceRepository
}

func (failingPendingRepo) ListPending(context.Context, time.Time) ([]persistence.AgentApprovalRequestRow, error) {
	return nil, errPendingListBoom
}
