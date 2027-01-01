package service

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/controlplane"
)

// GitHub #1115 stage 2a (event-subscriptions design, amendment 2026-12-16,
// section C): the service-level write sites of credential and connection
// events, and the request_id a verb's answer gains (C.1).

// eventsOf lists "kind:subject:state:namespace:project" for every event of
// kind written so far.
func (f *agentAdminFixture) eventsOf(kind string) []string {
	f.t.Helper()
	evs, err := f.c.repos.CompanionEvents.ReadAfter(context.Background(), 0, 500)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		if ev.Kind == kind {
			out = append(out, fmt.Sprintf("%s:%s:%s:%s", ev.SubjectID, ev.State, ev.Namespace, ev.ProjectID))
		}
	}
	return out
}

func TestCompanionEvents_1115_RequestIDAndCredentialSet(t *testing.T) {
	f := newFinance(t)
	f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "finance", Name: "bank",
		URL: "https://bank.invalid/mcp", Auth: agentadmin.MCPAuthInput{Mode: "static", Credential: "FIO"}}))
	res := f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "finance", Name: "FIO", Purpose: "test", Kind: "secret"})
	if res.RequestID == "" || res.RequestID != requestIDOf(res) {
		t.Fatalf("request_id %q, want the id approval_url ends in: %+v", res.RequestID, res)
	}
	slot, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), res.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.enterCredential(context.Background(), f.device, *slot, slot.RenderedSHA256, []byte(credCanary)); err != nil {
		t.Fatal(err)
	}
	f.svc.bg.Wait()
	if got, want := fmt.Sprint(f.eventsOf("credential")), fmt.Sprint([]string{"FIO:set:hermes:"}); got != want {
		t.Fatalf("credential events %s, want %s", got, want)
	}
	approvals := fmt.Sprint(f.eventsOf("approval"))
	for _, want := range []string{res.RequestID + ":approved:hermes:", res.RequestID + ":applied:hermes:"} {
		if !contains(f.eventsOf("approval"), want) {
			t.Errorf("approval events %s lack %s", approvals, want)
		}
	}
}

func TestCompanionEvents_1115_TestConnectionFailedThenRecovered(t *testing.T) {
	f := newFinance(t)
	api := newRecordingAPI(t, http.StatusOK)
	f.addAPI("fio", api.srv.URL+"/v1", "FIO", "GET")
	wantCode(t, f.mustTestConn("finance", "fio"), agentadmin.ConnCredentialMissing, "")
	f.storeCredential("FIO", credCanary)
	wantCode(t, f.mustTestConn("finance", "fio"), agentadmin.ConnOK, "2xx")
	wantCode(t, f.mustTestConn("finance", "fio"), agentadmin.ConnOK, "2xx") // still ok: no event
	got := fmt.Sprint(f.eventsOf("connection"))
	want := fmt.Sprint([]string{"fio:test_failed::hermes--finance", "fio:ok::hermes--finance"})
	if got != want {
		t.Fatalf("connection events %s, want %s", got, want)
	}
}

func TestCompanionEvents_1115_FirstProbeOKWritesNone(t *testing.T) {
	f := newFinance(t)
	api := newRecordingAPI(t, http.StatusOK)
	f.addAPI("fio", api.srv.URL+"/v1", "", "GET")
	wantCode(t, f.mustTestConn("finance", "fio"), agentadmin.ConnOK, "2xx")
	if got := f.eventsOf("connection"); len(got) != 0 {
		t.Fatalf("a first ok probe recorded %v; ok is only a recovery", got)
	}
}

func TestCompanionEvents_1115_ConnectorAuthAlertRecordsAuthFailing(t *testing.T) {
	f := newFinance(t)
	f.c.recordConnectorAuthEvent(context.Background(), controlplane.ConnectorAuthFailure{ProjectID: "hermes--finance", Server: "bank", Count: 3})
	if got, want := fmt.Sprint(f.eventsOf("connection")), fmt.Sprint([]string{"bank:auth_failing::hermes--finance"}); got != want {
		t.Fatalf("connection events %s, want %s", got, want)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
