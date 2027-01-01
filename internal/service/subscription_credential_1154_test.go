package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/companionsub"
)

// GitHub #1154 (found at production, a Home Assistant agent on 2026.12.3):
// subscribe names a credential, and request_credential refused that name
// because no server, API or schedule used it.
func TestRequestCredential1154_ASubscriptionBearerIsAUse(t *testing.T) {
	f, subs := subscriptionFixture(t)
	ctx := context.Background()
	f.key.KeyHash, f.key.KeyPrefix, f.key.CreatedAt = "h1154", "sk-vornik-x", time.Now().UTC()
	if err := f.c.repos.APIKeys.Create(ctx, f.key); err != nil {
		t.Fatal(err)
	}
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "house", Purpose: "The house"})
	ask := func(name string) agentadmin.Result {
		return f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "house", Name: name, Purpose: "check each notice", Kind: "secret"})
	}
	if res := ask("HA_HOOK"); res.Effect != agentadmin.EffectRefused || !strings.Contains(res.Reason, "subscribe") {
		t.Fatalf("a name nothing uses: %+v", res)
	}
	sub, err := subs.Subscribe(ctx, f.key, companionsub.Input{URL: "https://hooks.example/ha", Credential: "HA_HOOK", Kinds: []string{"approval"}})
	if err != nil {
		t.Fatal(err)
	}
	res := ask("HA_HOOK") // the target still waits for approval
	if res.Effect != agentadmin.EffectAwaiting || strings.Count(res.Sentence, "event notices to hooks.example") != 1 {
		t.Fatalf("with the target pending: %+v", res)
	}
	if other := ask("OTHER"); other.Effect != agentadmin.EffectRefused {
		t.Fatalf("another name: %+v", other)
	}
	f.decideRequest(sub.RequestID, true)
	st, err := f.svc.loadState(ctx, "hermes", f.key.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.SubscriptionTargets) != 1 || st.SubscriptionTargets[0].TokenFrom != "secret://hermes/HA_HOOK" {
		t.Fatalf("with the target live: %+v", st.SubscriptionTargets)
	}
}
