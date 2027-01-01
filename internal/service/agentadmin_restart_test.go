package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/ratelimit"
)

// restarted is the fixture's daemon after a restart: what a process keeps in
// memory about approvals is gone, the database and the files are not.
func (f *agentAdminFixture) restarted() {
	f.c.approverDevicesOnce, f.c.approverDevices, f.c.agentAdminSvc = sync.Once{}, nil, nil
}

// Upgrade test 2026-12-26: a request filed before a restart could not be
// approved after it. The phone was told "This kind of request cannot be
// approved by this version of Vornik yet" until something else, such as the
// assistant's next call, happened to build the agent admin service.
func TestApprovalsAfterARestart(t *testing.T) {
	for name, start := range map[string]func(*testing.T, *agentAdminFixture){
		"the phone opens a page": func(_ *testing.T, f *agentAdminFixture) {
			mux := http.NewServeMux()
			f.c.mountApproverDevicePages(mux)
			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ui/approve/", nil))
		},
		// The ticker re-applies what was approved just before the restart.
		"the housekeeping starts": func(t *testing.T, f *agentAdminFixture) {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			f.c.startApproverDeviceTicker(ctx)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAgentAdminFixture(t)
			f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
			res := f.do(agentadmin.VerbSetBudget, map[string]any{"project": "finance", "monthly_usd": 9})
			f.restarted()
			start(t, f)
			f.approve(res)
			id := res.ApprovalURL[strings.LastIndex(res.ApprovalURL, "/")+1:]
			if r, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), id); err != nil || r.AppliedAt == nil || r.ApplyError != "" {
				t.Fatalf("the approved change did not take effect: %+v, %v", r, err)
			}
		})
	}
}

// Review 20261226-66ee F3.1: the build reads the templates from the disk while
// they are missing, and it ran before the per-IP limit, for every caller.
func TestApprovalPages_ARefusedCallBuildsNothing(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.restarted()
	f.c.perIPLimiter = ratelimit.NewPerIPLimiter()
	f.c.Config.API.RateLimit.PerIP.RPS, f.c.Config.API.RateLimit.PerIP.Burst = 1, 1
	mux := http.NewServeMux()
	f.c.mountApproverDevicePages(mux)
	for i, limited := range []bool{false, true} {
		f.c.agentAdminSvc = nil
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ui/pair", nil))
		if (w.Code == http.StatusTooManyRequests) != limited {
			t.Fatalf("call %d: status %d, limited should be %v", i+1, w.Code, limited)
		}
		if built := f.c.agentAdminSvc != nil; built == limited {
			t.Errorf("call %d: built = %v, limited = %v", i+1, built, limited)
		}
	}
}
