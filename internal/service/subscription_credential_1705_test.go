package service

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/companionsub"
)

// GitHub #1705: subscribe is the other push an assistant points at an
// address of its choice. It may not carry a connection's credential, nor any
// credential over http, and the phone's first text names the one it carries.
func TestSubscribeCredential_1705(t *testing.T) {
	f, subs := subscriptionFixture(t)
	ctx := context.Background()
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "house", Purpose: "The house"})
	res := f.do(agentadmin.VerbAddAPI, agentadmin.AddAPIInput{Project: "house", Name: "bank", BaseURL: "https://bank.example/v1",
		Methods: []string{"GET"}, Auth: agentadmin.APIAuthInput{Credential: "BANK_KEY"}})
	if res.Effect != agentadmin.EffectAwaiting {
		t.Fatalf("add_api: %+v", res)
	}
	f.decideRequest(res.RequestID, true)
	sub := func(url, credential string) (companionsub.Result, error) {
		return subs.Subscribe(ctx, f.key, companionsub.Input{URL: url, Credential: credential, Kinds: []string{"run"}})
	}
	if _, err := sub("https://hooks.example/h", "BANK_KEY"); err == nil || !strings.Contains(err.Error(), "belongs to the connection bank") {
		t.Fatalf("a connection's credential: %v", err)
	}
	if _, err := sub("http://hooks.example/h", "HOOK"); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("a credential over http: %v", err)
	}
	got, err := sub("https://hooks.example/h", "HOOK")
	if err != nil {
		t.Fatal(err)
	}
	row, err := f.c.repos.ApproverDevices.GetRequest(ctx, got.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(row.Rendered), "your stored credential HOOK") {
		t.Fatalf("the plain view does not name the credential: %s", row.Rendered)
	}
}
