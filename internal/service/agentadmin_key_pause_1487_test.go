package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1487: entering a static key pauses every live standing approval of
// the assistant (agent-administered design §22.2.16, deliberate). The page the
// person approves on named only the approvals that send through the replaced
// key, said nothing at all for a new key, and nobody was told how many had
// been paused. These tests read the phone's own pages.

const allPaused1487 = "Entering it pauses all standing approvals of this assistant until you confirm them on the Standing approvals page."

// phone1487 does one request on the approver pages as the fixture's phone.
func phone1487(t *testing.T, f *agentAdminFixture, method, path string, form url.Values) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(&http.Cookie{Name: approverdevice.CookieName, Value: f.deviceToken})
	rec := httptest.NewRecorder()
	f.c.HTTPServer.Handler.ServeHTTP(rec, req)
	if rec.Code >= http.StatusBadRequest {
		t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
	}
	if to := rec.Header().Get("Location"); to != "" { // as a browser does
		for _, c := range rec.Result().Cookies() {
			if c.Name == approverdevice.CookieName && c.Value != "" {
				f.deviceToken = c.Value
			}
		}
		return phone1487(t, f, http.MethodGet, to, nil)
	}
	return rec.Body.String()
}

func TestStaticKey1487_ThePageSaysThatAllStandingApprovalsPause(t *testing.T) {
	for _, tc := range []struct{ name, credential string }{{"a replaced key", "MAIL_TOKEN"}, {"a new key", "THIRD_TOKEN"}} {
		t.Run(tc.name, func(t *testing.T) {
			f, grants := staticTransitionFixture(t)
			if tc.credential == "THIRD_TOKEN" {
				ws := newWriteServer(t)
				f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "comms", Name: "third", URL: ws.srv.URL + "/mcp/third",
					Auth: agentadmin.MCPAuthInput{Mode: "static", Credential: tc.credential}, Account: &agentadmin.AccountInput{Label: "third"}}))
			}
			res := f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "comms", Name: tc.credential, Purpose: "read mail", Kind: "secret"})
			row, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), requestIDOf(res))
			if err != nil {
				t.Fatal(err)
			}
			path := "/ui/approve/" + row.ID
			if page := phone1487(t, f, http.MethodGet, path, nil); !strings.Contains(page, allPaused1487) {
				t.Errorf("the page does not say what entering the key pauses:\n%s", page)
			}
			after := phone1487(t, f, http.MethodPost, path, url.Values{"decision": {"approve"}, "rendered_sha256": {row.RenderedSHA256}, "value": {credCanary}})
			f.svc.bg.Wait()
			for _, g := range grants {
				if !suspended(t, f, g.ID) {
					t.Fatal("the control: a standing approval was not paused")
				}
			}
			if !strings.Contains(after, "2 standing approval(s) of this assistant are paused") || strings.Contains(after, credCanary) {
				t.Errorf("the result does not say how many were paused:\n%s", after)
			}
		})
	}
}

// Without a standing approval there is nothing to report.
func TestStaticKey1487_NothingPausedSaysNothing(t *testing.T) {
	f := accountGrantFixture(t, agentadmin.MCPAuthInput{Mode: "static"}, map[string]*agentadmin.AccountInput{"mail": {Label: "work"}})
	res := f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "comms", Name: "MAIL_TOKEN", Purpose: "rotate", Kind: "secret"})
	row, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), requestIDOf(res))
	if err != nil {
		t.Fatal(err)
	}
	after := phone1487(t, f, http.MethodPost, "/ui/approve/"+row.ID, url.Values{"decision": {"approve"}, "rendered_sha256": {row.RenderedSHA256}, "value": {credCanary}})
	f.svc.bg.Wait()
	if strings.Contains(after, "standing approval(s)") {
		t.Errorf("reported a pause of nothing: %s", after)
	}
}

// The connector page stores a typed key without that request's page, so it
// says the same itself, before and after.
func TestStaticKey1487_TheConnectorPageSaysItToo(t *testing.T) {
	f := newConnectorFixture(t, nil)
	f.c.repos.BrokerGrants = &oneGrant1487{BrokerGrantRepository: f.c.repos.BrokerGrants}
	pv, err := f.pages.Preview(context.Background(), "agenda", f.choice(""))
	if err != nil {
		t.Fatal(err)
	}
	page := phone1487(t, f.agentAdminFixture, http.MethodGet, "/ui/approve/connectors/agenda?namespace=hermes&project=personal", nil)
	if !strings.Contains(page, allPaused1487) {
		t.Errorf("the connector page does not say what entering the key pauses:\n%s", page)
	}
	after := phone1487(t, f.agentAdminFixture, http.MethodPost, "/ui/approve/connectors/agenda", url.Values{"namespace": {"hermes"}, "project": {"personal"},
		"shown": {pv.Shown}, "credential_CALENDAR_TOKEN": {credCanary}})
	if !strings.Contains(after, "1 standing approval(s) of this assistant are paused") {
		t.Errorf("the connector's result does not say how many were paused:\n%s", after)
	}
}

// oneGrant1487 is a store that holds one live standing approval of hermes.
type oneGrant1487 struct {
	persistence.BrokerGrantRepository
}

func (*oneGrant1487) List(context.Context, persistence.BrokerGrantFilter) ([]*persistence.BrokerStandingGrant, error) {
	return []*persistence.BrokerStandingGrant{{ID: "g1", Namespace: "hermes", Active: true, UsesLeft: 1, ExpiresAt: time.Now().Add(time.Hour)}}, nil
}

func (*oneGrant1487) Suspend(context.Context, string, time.Time) (bool, error) { return true, nil }
