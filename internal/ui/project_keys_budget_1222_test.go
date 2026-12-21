package ui

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// usageStub1222 answers the key spend the budget gate counts.
type usageStub1222 struct {
	persistence.TaskLLMUsageRepository
	spend float64
}

func (u usageStub1222) SumCostByAPIKey(context.Context, string, time.Time, time.Time) (float64, error) {
	return u.spend, nil
}

// GitHub #1222 (per-project API keys design, amendment 2026-12-21): the
// project's Keys page shows a companion key's cap and spend and changes the
// cap through api.SetCompanionKeyBudgetCap, audited.
func TestProjectKeys1222_ShowsAndChangesTheCap(t *testing.T) {
	c := newOAuthConsole673(t)
	WithLLMUsageRepository(usageStub1222{spend: 7.5})(c.srv)
	k := c.key("p1", "sk-vornik-bc1", "claude-code")
	capUSD := 25.0
	if err := c.keys.UpdateBudgetCap(context.Background(), k.ID, &capUSD); err != nil {
		t.Fatal(err)
	}
	body := c.keysPage(http.MethodGet, nil, true).Body.String()
	for _, want := range []string{`name="action" value="budget-cap"`, "7.50 USD of 25.00 USD"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the keys page lacks %q", want)
		}
	}

	body = c.keysPage(http.MethodPost, url.Values{"action": {"budget-cap"}, "key_id": {k.ID}, "budget_cap_usd": {"40"}}, true).Body.String()
	if !strings.Contains(body, "now has a spending cap of 40.00 USD") {
		t.Fatalf("no success notice: %s", body)
	}
	got, _ := c.keys.GetByID(context.Background(), k.ID)
	if got.BudgetCapUSD == nil || *got.BudgetCapUSD != 40 {
		t.Fatalf("stored %v", got.BudgetCapUSD)
	}
	var audited bool
	for _, e := range c.audit.rows {
		audited = audited || (e.Action == "companion.key.budget_cap" && e.Target == k.ID)
	}
	if !audited {
		t.Fatal("no companion.key.budget_cap row")
	}

	c.keysPage(http.MethodPost, url.Values{"action": {"budget-cap"}, "key_id": {k.ID}, "budget_cap_usd": {""}}, true)
	if got, _ = c.keys.GetByID(context.Background(), k.ID); got.BudgetCapUSD != nil {
		t.Fatalf("an empty cap did not clear it: %v", *got.BudgetCapUSD)
	}

	for _, bad := range []string{"0", "-5", "NaN", "Inf", "abc"} {
		body = c.keysPage(http.MethodPost, url.Values{"action": {"budget-cap"}, "key_id": {k.ID}, "budget_cap_usd": {bad}}, true).Body.String()
		if !strings.Contains(body, "above 0") {
			t.Errorf("%q accepted or no reason given", bad)
		}
	}
	if got, _ = c.keys.GetByID(context.Background(), k.ID); got.BudgetCapUSD != nil {
		t.Fatalf("a refused value landed: %v", *got.BudgetCapUSD)
	}

	other := c.key("p2", "sk-vornik-bc2", "claude-code")
	c.keysPage(http.MethodPost, url.Values{"action": {"budget-cap"}, "key_id": {other.ID}, "budget_cap_usd": {"99"}}, true)
	if got, _ = c.keys.GetByID(context.Background(), other.ID); got.BudgetCapUSD != nil {
		t.Fatal("another project's key was changed")
	}
}
