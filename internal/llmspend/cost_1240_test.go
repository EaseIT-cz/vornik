package llmspend

import (
	"context"
	"math"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

type markedPricing struct {
	fixedPricing
	notional bool
}

func (m markedPricing) Notional(string) (bool, bool) { return m.notional, true }

// GitHub #1240: which figure a row counts, and what it is labelled. The whole
// row is 1000 prompt tokens, $1 calculated.
func TestCost1240_WhatARowCounts(t *testing.T) {
	usd := func(v float64) *float64 { return &v }
	for name, tc := range map[string]struct {
		pricing PricingTable
		in      Input
		want    float64
		source  string
	}{
		"no provider cost":            {fixedPricing{}, Input{}, 1, persistence.CostSourceComputed},
		"the provider's cost":         {fixedPricing{}, Input{ProviderCostUSD: usd(0.25)}, 0.25, persistence.CostSourceProvider},
		"a free model":                {fixedPricing{}, Input{ProviderCostUSD: usd(0)}, 0, persistence.CostSourceProvider},
		"a negative cost is not one":  {fixedPricing{}, Input{ProviderCostUSD: usd(-1)}, 1, persistence.CostSourceComputed},
		"some calls charged":          {fixedPricing{}, Input{ProviderCostUSD: usd(0.25), Unreported: Tokens{Prompt: 400}}, 0.65, persistence.CostSourceComputed},
		"this machine":                {fixedPricing{}, Input{Recipient: "local"}, 1, persistence.CostSourceNotional},
		"a private address":           {fixedPricing{}, Input{Recipient: "openai:10.1.2.3"}, 1, persistence.CostSourceNotional},
		"a private IPv6 address":      {fixedPricing{}, Input{Recipient: "openai:fd00::1"}, 1, persistence.CostSourceNotional},
		"a public address":            {fixedPricing{}, Input{Recipient: "openai:203.0.113.5"}, 1, persistence.CostSourceComputed},
		"a vendor":                    {fixedPricing{}, Input{Recipient: "anthropic:anthropic"}, 1, persistence.CostSourceComputed},
		"marked self-hosted":          {markedPricing{notional: true}, Input{Recipient: "openai:203.0.113.5"}, 1, persistence.CostSourceNotional},
		"a local relay marked paid":   {markedPricing{}, Input{Recipient: "local"}, 1, persistence.CostSourceComputed},
		"a cache hit reached no one":  {fixedPricing{}, Input{CacheHit: true, CostUSD: usd(0)}, 0, ""},
		"the caller's own calculated": {fixedPricing{}, Input{CostUSD: usd(3), ProviderCostUSD: usd(2)}, 2, persistence.CostSourceProvider},
	} {
		tc.in.ProjectID, tc.in.Model, tc.in.PromptTokens = "p", "m", 1000
		repo := &fakeRepo{}
		New(repo, tc.pricing, "s", "r").Record(context.Background(), tc.in)
		row := repo.rows[0]
		if math.Abs(row.CostUSD-tc.want) > 1e-9 || row.CostSource != tc.source {
			t.Errorf("%s: %v %q, want %v %q", name, row.CostUSD, row.CostSource, tc.want, tc.source)
		}
		computed := 1.0
		if tc.in.CostUSD != nil {
			computed = *tc.in.CostUSD
		}
		if row.ComputedCostUSD == nil || *row.ComputedCostUSD != computed {
			t.Errorf("%s: the calculated cost was not kept: %v", name, row.ComputedCostUSD)
		}
		if charged := tc.in.ProviderCostUSD != nil && *tc.in.ProviderCostUSD >= 0; charged != (row.ProviderCostUSD != nil) {
			t.Errorf("%s: provider cost %v", name, row.ProviderCostUSD)
		}
	}
}

// A loop of calls: the charges add up, and the silent calls' tokens stay apart.
func TestCost1240_ReportedAddsUp(t *testing.T) {
	a, b := 0.25, 0.0
	var r Reported
	r.Add(nil, Tokens{1, 2, 3, 4})
	if r.CostUSD != nil {
		t.Fatal("a call without a cost became a cost")
	}
	r.Add(&a, Tokens{100, 100, 100, 100})
	r.Add(&b, Tokens{100, 100, 100, 100})
	r.Add(nil, Tokens{1, 2, 3, 4})
	if *r.CostUSD != 0.25 || r.Unreported != (Tokens{2, 4, 6, 8}) || a != 0.25 {
		t.Errorf("%v %+v", *r.CostUSD, r.Unreported)
	}
}
