package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1062 B (instinct layer design, amendment 2026-12-09, item 1): the
// operator demotes active retry-resolved lessons with an explicit command;
// the scorer never does it silently.

type demoteStubRepo struct {
	*stubInstinctRepo
	demoted []string
}

func (d *demoteStubRepo) Demote(_ context.Context, id string) error {
	d.demoted = append(d.demoted, id)
	return nil
}

func demoteRows() []*persistence.Instinct {
	return []*persistence.Instinct{
		{ID: "ins_retry_active", ProjectID: "p1", Domain: persistence.InstinctDomainRecovery, Status: persistence.InstinctStatusActive, Action: persistence.RetryResolvedAction("output_cap")},
		{ID: "ins_retry_promoted", ProjectID: "p2", Domain: persistence.InstinctDomainRecovery, Status: persistence.InstinctStatusPromoted, Action: persistence.RetryResolvedAction("context_timeout")},
		{ID: "ins_retry_candidate", ProjectID: "p1", Domain: persistence.InstinctDomainRecovery, Status: persistence.InstinctStatusCandidate, Action: persistence.RetryResolvedAction("iteration_cap")},
		{ID: "ins_swap_active", ProjectID: "p1", Domain: persistence.InstinctDomainWorkflow, Status: persistence.InstinctStatusActive, Action: "swapping off tool file_edit resolved the step"},
	}
}

func demotePost(s *Server, key, body string) *httptest.ResponseRecorder {
	req := withAdminKeyContext(authEnabledReq(httptest.NewRequest(http.MethodPost, "/api/v1/admin/instincts/demote", strings.NewReader(body))), key)
	rec := httptest.NewRecorder()
	s.AdminInstinctsDemote(rec, req)
	return rec
}

func TestAdminInstinctsDemote_DryRunChangesNothing_1062(t *testing.T) {
	repo := &demoteStubRepo{stubInstinctRepo: &stubInstinctRepo{rows: demoteRows()}}
	s := instinctTestServer(repo, fixedScorer{}, nil)
	rec := demotePost(s, "sk-admin-x", `{"shape":"retry-resolved","dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body.String())
	}
	var resp InstinctDemoteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.DryRun || len(resp.Instincts) != 2 || len(repo.demoted) != 0 {
		t.Fatalf("dry run: %+v, demoted %v; want the two active/promoted retry lessons listed and nothing demoted", resp, repo.demoted)
	}
}

func TestAdminInstinctsDemote_DemotesOnlyActiveRetryLessons_1062(t *testing.T) {
	repo := &demoteStubRepo{stubInstinctRepo: &stubInstinctRepo{rows: demoteRows()}}
	audit := &stubAdminAuditRepo{}
	s := instinctTestServer(repo, fixedScorer{}, audit)
	rec := demotePost(s, "sk-admin-x", `{"shape":"retry-resolved"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body.String())
	}
	got := strings.Join(repo.demoted, ",")
	if got != "ins_retry_active,ins_retry_promoted" && got != "ins_retry_promoted,ins_retry_active" {
		t.Fatalf("demoted %q; want exactly the active and promoted retry lessons (never a swap lesson or a candidate)", got)
	}
	if n := len(audit.rows); n != 2 {
		t.Fatalf("%d audit rows; want one per demoted instinct", n)
	}
}

func TestAdminInstinctsDemote_Refusals_1062(t *testing.T) {
	repo := &demoteStubRepo{stubInstinctRepo: &stubInstinctRepo{rows: demoteRows()}}
	s := instinctTestServer(repo, fixedScorer{}, nil)
	if rec := demotePost(s, "sk-user-x", `{"shape":"retry-resolved"}`); rec.Code != http.StatusForbidden {
		t.Errorf("non-admin: HTTP %d, want 403", rec.Code)
	}
	if rec := demotePost(s, "sk-admin-x", `{"shape":"everything"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown shape: HTTP %d, want 400", rec.Code)
	}
	plain := instinctTestServer(&stubInstinctRepo{rows: demoteRows()}, fixedScorer{}, nil)
	if rec := demotePost(plain, "sk-admin-x", `{"shape":"retry-resolved"}`); rec.Code != http.StatusNotImplemented {
		t.Errorf("a repository without Demote: HTTP %d, want 501", rec.Code)
	}
	if len(repo.demoted) != 0 {
		t.Fatalf("a refused call demoted %v", repo.demoted)
	}
}
