package ui

// Incident 2026-12-26 (#1491): under the filter Regressed every row said
// "review it on the detail page (re-propose / rollback happen there)", with no
// link and no action, about changes Vornik had already rolled back.

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/controlplane"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

var allProposalStatuses = []string{
	persistence.ProposalStatusDraft, persistence.ProposalStatusApproved, persistence.ProposalStatusApplied,
	persistence.ProposalStatusRejected, persistence.ProposalStatusRolledBack, persistence.ProposalStatusRegressed,
}

func regressedLedger1491(t *testing.T) (persistence.ProposalRepository, persistence.CostTuningCanaryRepository) {
	t.Helper()
	db := sqlitetest.Memory(t)
	return sqlite.NewProposalRepository(db.DB), sqlite.NewCostTuningCanaryRepository(db.DB)
}

func closeCanary1491(t *testing.T, repo persistence.CostTuningCanaryRepository, id, status, reason string) {
	t.Helper()
	at := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
	c := &persistence.CostTuningCanary{ProposalID: id, SwarmID: "s", Role: "writer", Knob: "K",
		AppliedAt: at.Add(-time.Hour), BaselineStart: at.Add(-2 * time.Hour), WindowUntil: at.Add(time.Hour), Status: persistence.CanaryStatusOpen}
	if err := repo.Open(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if err := repo.Finalize(context.Background(), id, status, reason, at); err != nil {
		t.Fatal(err)
	}
}

func proposalsPage1491(t *testing.T, s *Server, query string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.AdminControlPlane(rec, httptest.NewRequest(http.MethodGet, "/admin/control-plane?section=proposals&"+query, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	return html.UnescapeString(rec.Body.String())
}

func TestProposals_RegressedRowSaysWhatHappened_1491(t *testing.T) {
	const when = "2026-12-20 09:30 UTC"
	for name, tc := range map[string]struct {
		canary, reason string // canary status; "" = no record
		want, wantNot  []string
	}{
		"rolled back by Vornik": {persistence.CanaryStatusRegressed, "A1 quality regressed: post 0.300 < baseline 0.900",
			[]string{"so Vornik rolled it back on " + when, "Recorded reason: A1 quality regressed: post 0.300 < baseline 0.900"}, nil},
		"rolled back, by whom is not known": {persistence.CanaryStatusRegressed, controlplane.CanaryReasonAlreadyRolledBack,
			[]string{"by Vornik or by a person", "noticed it on " + when}, []string{"made results worse", "Recorded reason"}},
		"no record":               {"", "", []string{"This change was rolled back. There is no record"}, []string{"made results worse"}},
		"a record of another end": {persistence.CanaryStatusPassed, "fine", []string{"There is no record"}, []string{"made results worse", "fine</div>"}},
	} {
		t.Run(name, func(t *testing.T) {
			repo, canaries := regressedLedger1491(t)
			seedProposal(t, repo, "rg1", "cost cut", persistence.ProposalStatusRegressed, true, "cost-quality-detector")
			if tc.canary != "" {
				closeCanary1491(t, canaries, "rg1", tc.canary, tc.reason)
			}
			s := NewServer(WithProposalStore(repo), WithCostCanaries(canaries), WithProposalApplier(&fakeUIApplier{}))
			for _, query := range []string{"status=REGRESSED", "proposal=rg1"} {
				body := proposalsPage1491(t, s, query)
				for _, want := range append(tc.want, `name="action" value="dismiss"`) {
					if !strings.Contains(body, want) {
						t.Errorf("%s: missing %q", query, want)
					}
				}
				for _, not := range append(tc.wantNot, "detail page", `name="action" value="rollback"`) {
					if strings.Contains(body, not) {
						t.Errorf("%s: must not say %q", query, not)
					}
				}
			}
		})
	}
}

func TestProposals_UnreadableRecordIsNotNoRecord_1491(t *testing.T) {
	repo := newProposalRepoUI(t)
	seedProposal(t, repo, "rg1", "cost cut", persistence.ProposalStatusRegressed, true, "d")
	closed := sqlitetest.Memory(t)
	_ = closed.DB.Close()
	canaries := sqlite.NewCostTuningCanaryRepository(closed.DB)
	body := proposalsPage1491(t, NewServer(WithProposalStore(repo), WithCostCanaries(canaries)), "status=REGRESSED")
	if !strings.Contains(body, "could not be read") || strings.Contains(body, "There is no record") {
		t.Error("a failed read must be told from a missing record")
	}
}

func TestProposals_EveryRowLinksToItsPage_1491(t *testing.T) {
	repo := newProposalRepoUI(t)
	for _, st := range allProposalStatuses {
		seedProposal(t, repo, "p-"+st, "change "+st, st, true, "d")
	}
	s := NewServer(WithProposalStore(repo))
	for _, st := range allProposalStatuses {
		href := "/ui/admin/control-plane?section=proposals&proposal=p-" + st
		if !strings.Contains(proposalsPage1491(t, s, "status="+st), `href="`+href+`"`) {
			t.Errorf("the %s row has no link to its page", st)
		}
		if !strings.Contains(proposalsPage1491(t, s, "proposal=p-"+st), "change "+st) {
			t.Errorf("the link of the %s row does not show it", st)
		}
	}
}

func dismiss1491(s *Server, id string) string {
	form := url.Values{"id": {id}, "action": {"dismiss"}, "status": {"REGRESSED"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/control-plane", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.AdminControlPlane(rec, req)
	return rec.Header().Get("Location")
}

func TestProposals_DismissRegressed_1491(t *testing.T) {
	repo, canaries := regressedLedger1491(t)
	seedProposal(t, repo, "rg1", "cost cut", persistence.ProposalStatusRegressed, true, "d")
	closeCanary1491(t, canaries, "rg1", persistence.CanaryStatusRegressed, "A1 quality regressed")
	audit := &stubAdminAuditRepo{}
	s := NewServer(WithProposalStore(repo), WithCostCanaries(canaries), WithAdminAuditRepository(audit))

	if loc := dismiss1491(s, "rg1"); loc != "/ui/admin/control-plane?section=proposals&status=REGRESSED&done=dismissed" {
		t.Errorf("redirect = %q", loc)
	}
	if body := proposalsPage1491(t, s, "status=REGRESSED"); strings.Contains(body, "cost cut") {
		t.Error("the dismissed row is still under Regressed")
	}
	body := proposalsPage1491(t, s, "status=ROLLED_BACK")
	if !strings.Contains(body, "cost cut") || !strings.Contains(body, "Recorded reason: A1 quality regressed") {
		t.Error("the dismissed row must be under Rolled back, with its reason")
	}
	if len(audit.rows) != 1 || audit.rows[0].Action != "control-plane-proposal.dismissed" || audit.rows[0].Target != "rg1" {
		t.Errorf("audit = %+v", audit.rows)
	}
	// The knob keeps cooling down: the cooldown is the canary row.
	if on, err := canaries.HasActiveCooldown(context.Background(), "s", "writer", "K", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); err != nil || !on {
		t.Errorf("cooldown after dismissal = %v, %v", on, err)
	}
	// A second click changes nothing and is not audited.
	if loc := dismiss1491(s, "rg1"); !strings.HasSuffix(loc, "done=not-regressed") || len(audit.rows) != 1 {
		t.Errorf("second dismissal: %q, %d audit rows", loc, len(audit.rows))
	}
}

func TestProposals_OnlyARegressedChangeIsDismissed_1491(t *testing.T) {
	repo := newProposalRepoUI(t)
	audit := &stubAdminAuditRepo{}
	s := NewServer(WithProposalStore(repo), WithAdminAuditRepository(audit))
	for _, st := range allProposalStatuses[:5] {
		seedProposal(t, repo, st, "change "+st, st, true, "d")
		if strings.Contains(proposalsPage1491(t, s, "status="+st), `name="action" value="dismiss"`) {
			t.Errorf("%s offers Dismiss", st)
		}
		if loc := dismiss1491(s, st); !strings.HasSuffix(loc, "done=not-regressed") {
			t.Errorf("%s: %q", st, loc)
		}
		if p, _ := repo.GetByID(context.Background(), st); p.Status != st {
			t.Errorf("%s became %s", st, p.Status)
		}
	}
	if len(audit.rows) != 0 {
		t.Errorf("a refused dismissal is audited: %+v", audit.rows)
	}
}

// A regressed workflow proposal is still in effect: its row and its page say so
// and offer Rollback, a healing candidate's row too.
func TestProposals_RegressedWorkflowOffersRollback_1491(t *testing.T) {
	for _, healing := range []bool{false, true} {
		wf := newStubProposalsRepo()
		seedWorkflowProposal(wf, "wpr-9", "ingest", persistence.WorkflowProposalStatusRegressed)
		opts := []ServerOption{WithProposalStore(newProposalRepoUI(t)), WithWorkflowProposalsRepository(wf),
			WithWorkflowApplierUI(&stubUIApplier{}), WithHealingCandidatePromoter(&stubPromoterUI{}), WithHealingTrialRunner(&stubTrialRunnerUI{})}
		if healing {
			cands := newStubHealingCandidateRepoUI()
			seedCandidate(cands, "whc-r", persistence.HealingCandidateTrialPassed) // links wpr-9
			opts = append(opts, WithHealingCandidateRepository(cands))
		}
		const rollback = `action="/ui/admin/workflow-proposals/wpr-9/rollback"`
		pages := func(s *Server) map[string]string {
			rec := httptest.NewRecorder()
			s.AdminWorkflowProposalDetail(rec, httptest.NewRequest(http.MethodGet, "/admin/workflow-proposals/wpr-9", nil), "wpr-9")
			return map[string]string{"row": proposalsPage1491(t, s, "status=REGRESSED"), "page": html.UnescapeString(rec.Body.String())}
		}
		for name, body := range pages(NewServer(append(opts, WithWorkflowRollbackerUI(&stubUIRollbacker{}))...)) {
			if !strings.Contains(body, cpWorkflowRegressedNote) || !strings.Contains(body, rollback) {
				t.Errorf("healing %v, %s: no true sentence or no rollback", healing, name)
			}
			for _, not := range []string{"wpr-9/decide", "wpr-9/apply", "whc-r/promote", "whc-r/run-trial", `value="dismiss"`, "is unchanged until Apply"} {
				if strings.Contains(body, not) {
					t.Errorf("healing %v, %s offers or says %q", healing, name, not)
				}
			}
			if name == "row" && !strings.Contains(body, `href="/ui/admin/workflow-proposals/wpr-9"`) {
				t.Errorf("healing %v: the row has no link to its page", healing)
			}
		}
		for name, body := range pages(NewServer(opts...)) {
			if strings.Contains(body, rollback) {
				t.Errorf("healing %v, %s: rollback offered with nothing behind it", healing, name)
			}
		}
	}
}
