package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// ledger1504 is a ledger of 520 rows, more than the 500 the page used to read:
// the oldest is applied, the next one rejected, and 518 drafts are newer. The
// newest row of all is applied to the file of the oldest.
func ledger1504(t *testing.T) persistence.ProposalRepository {
	t.Helper()
	db := sqlitetest.Memory(t)
	repo := sqlite.NewProposalRepository(db.DB)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(n int, id string) {
		p := &persistence.ControlPlaneProposal{ID: id, Title: "title " + id, Kind: persistence.ProposalKindConfig,
			BlastRadius: persistence.ProposalScopeDaemon, ProposedBy: "detector", ApplyTarget: "swarms/a.md", ApplyContent: "x",
			CreatedAt: at.Add(time.Duration(n) * time.Minute)}
		if err := repo.Create(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	decide := func(id, status string) {
		if err := repo.SetStatus(context.Background(), id, status, "human"); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(id string) {
		decide(id, persistence.ProposalStatusApproved)
		if err := repo.MarkApplied(context.Background(), id, "human", "{}"); err != nil {
			t.Fatal(err)
		}
	}
	add(0, "oldest-applied")
	apply("oldest-applied")
	add(1, "old-rejected")
	decide("old-rejected", persistence.ProposalStatusRejected)
	for i := 2; i < 519; i++ {
		add(i, fmt.Sprintf("draft-%03d", i))
	}
	time.Sleep(2 * time.Millisecond) // a later applied_at than the oldest row's
	add(519, "newest-applied")
	apply("newest-applied")
	return repo
}

var tab1504 = regexp.MustCompile(`(?s)(All current|Pending|Applied|Rejected|All sources) <span class="opacity-70">(\d+)</span>`)

func TestProposals_RowsBeyond500AreReachableAndCounted_1504(t *testing.T) {
	s := NewServer(WithProposalStore(ledger1504(t)))

	body := proposalsPage1491(t, s, "status=REJECTED")
	if !strings.Contains(body, "title old-rejected") || !strings.Contains(body, "Showing 1–1 of 1") {
		t.Error("an old row is not found under its status")
	}
	got := map[string]string{}
	for _, m := range tab1504.FindAllStringSubmatch(body, -1) {
		got[m[1]] = m[2]
	}
	for tab, want := range map[string]string{"All current": "519", "Pending": "517", "Applied": "2", "Rejected": "1"} {
		if got[tab] != want {
			t.Errorf("tab %s counts %q, want %s", tab, got[tab], want)
		}
	}

	last := proposalsPage1491(t, s, "page=11")
	if !strings.Contains(last, "Showing 501–519 of 519") || !strings.Contains(last, "title oldest-applied") {
		t.Error("the last page does not end with the oldest open row")
	}
	// A page past the end is the last page, not an empty one.
	if beyond := proposalsPage1491(t, s, "page=99"); !strings.Contains(beyond, "title oldest-applied") {
		t.Error("a page past the end is empty")
	}
}

// The newest row overwrote the file of the oldest, which stands on another
// page: Rollback must not be offered there, nor on the row's own page.
func TestProposals_SupersededIsJudgedAcrossPages_1504(t *testing.T) {
	s := NewServer(WithProposalStore(ledger1504(t)))
	for _, q := range []string{"page=11", "proposal=oldest-applied"} {
		body := proposalsPage1491(t, s, q)
		if !strings.Contains(body, "title oldest-applied") || strings.Contains(body, `name="action" value="rollback"`) {
			t.Errorf("%s: the overwritten change is missing or offers Rollback", q)
		}
	}
	if body := proposalsPage1491(t, s, "proposal=newest-applied"); !strings.Contains(body, `name="action" value="rollback"`) {
		t.Error("the live change does not offer Rollback")
	}
}

// Workflow proposals follow the ledger rows; the page on which one ends and the
// other begins must neither repeat nor lose a row.
func TestProposals_PageAcrossLedgerAndInbox_1504(t *testing.T) {
	repo := newProposalRepoUI(t)
	for i := 0; i < 48; i++ {
		seedProposal(t, repo, fmt.Sprintf("led-%02d", i), "ledger", persistence.ProposalStatusDraft, true, "d")
	}
	var wps []*persistence.WorkflowProposal
	for i := 0; i < 55; i++ {
		wps = append(wps, &persistence.WorkflowProposal{ID: fmt.Sprintf("wfp-%02d", i), WorkflowID: "wf", Status: persistence.WorkflowProposalStatusPending})
	}
	s := NewServer(WithProposalStore(repo), WithWorkflowProposalsRepository(&listOnlyWP1504{rows: wps}))
	seen := map[string]int{}
	ids := regexp.MustCompile(`proposal=(led-\d\d)"|/ui/admin/workflow-proposals/(wfp-\d\d)"`)
	for page, want := range map[int]int{1: 50, 2: 50, 3: 3} {
		n := 0
		for _, m := range ids.FindAllStringSubmatch(proposalsPage1491(t, s, fmt.Sprintf("page=%d", page)), -1) {
			seen[m[1]+m[2]]++
			n++
		}
		if n != want {
			t.Errorf("page %d shows %d rows, want %d", page, n, want)
		}
	}
	if len(seen) != 103 {
		t.Errorf("the pages show %d different rows, want 103", len(seen))
	}
}

type listOnlyWP1504 struct {
	persistence.WorkflowProposalRepository
	rows []*persistence.WorkflowProposal
}

func (r *listOnlyWP1504) List(context.Context, persistence.WorkflowProposalFilter) ([]*persistence.WorkflowProposal, error) {
	return r.rows, nil
}

// Nothing commits since 2026-09-26, and two settings apply proposals on their own.
func TestProposalPagesSayWhatHappens_1504(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(b)), " ")
	}
	if strings.Contains(read("admin_workflow_proposal.html"), "git-commit") {
		t.Error("the page says that Apply commits")
	}
	if n := strings.Count(read("admin_control_plane.html"), "without you, unless you switched on automatic apply"); n != 2 {
		t.Errorf("%d of 2 sentences name the automatic apply", n)
	}
}

// A ledger that cannot be read is said, on every section that reads it.
func TestProposals_FailedReadIsSaid_1504(t *testing.T) {
	db := sqlitetest.Memory(t)
	repo := sqlite.NewProposalRepository(db.DB)
	_ = db.DB.Close()
	s := NewServer(WithProposalStore(repo))
	for _, q := range []string{"", "proposal=x", "section=overview"} {
		body := cpPage1504(t, s, q)
		if !strings.Contains(body, "failed to load proposals") || strings.Contains(body, "was not found") || strings.Contains(body, "No proposals in this view") {
			t.Errorf("%q: the failed read is not said", q)
		}
	}
}

// The Overview counts what the Proposals tab counts, also beyond 500 drafts.
func TestControlPlaneOverviewCountsEveryDraft_1504(t *testing.T) {
	body := cpPage1504(t, NewServer(WithProposalStore(ledger1504(t))), "section=overview")
	if strings.Count(body, ">517<") != 2 { // the total, and its one source
		t.Error("the overview does not count the 517 drafts")
	}
}

func cpPage1504(t *testing.T, s *Server, query string) string {
	t.Helper()
	if !strings.Contains(query, "section=") {
		query = "section=proposals&" + query
	}
	rec := httptest.NewRecorder()
	s.AdminControlPlane(rec, httptest.NewRequest(http.MethodGet, "/admin/control-plane?"+query, nil))
	return rec.Body.String()
}
