package llmspend

import (
	"net/netip"
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// What a call cost and how that is known (GitHub #1240, ledger-completeness
// design, amendment 2026-12-23).

// Tokens is the billed counts of one or more calls. The JSON names are those of
// the agent's report (unreported_tokens).
type Tokens struct {
	Prompt        int `json:"prompt"`
	Completion    int `json:"completion"`
	CacheCreation int `json:"cache_creation"`
	CacheRead     int `json:"cache_read"`
}

// Fresh corrects counts whose prompt includes what a cache served (see
// FreshPromptTokens).
func (t Tokens) Fresh() Tokens {
	t.Prompt = int(FreshPromptTokens(int64(t.Prompt), int64(t.CacheCreation), int64(t.CacheRead)))
	return t
}

// Reported sums what the provider said it charged over several calls, and the
// tokens of the calls it said nothing about.
type Reported struct {
	CostUSD    *float64
	Unreported Tokens
	// Recipient names who received the last call's prompt (GitHub #819).
	Recipient string
}

// Add counts one call; cost is nil when its reply carried none.
func (r *Reported) Add(cost *float64, t Tokens) {
	if cost == nil {
		r.Unreported.Prompt += t.Prompt
		r.Unreported.Completion += t.Completion
		r.Unreported.CacheCreation += t.CacheCreation
		r.Unreported.CacheRead += t.CacheRead
		return
	}
	sum := *cost
	if r.CostUSD != nil {
		sum += *r.CostUSD
	}
	r.CostUSD = &sum
}

// Cost is what one ledger row says its calls cost.
type Cost struct {
	// USD is what spend and budgets count.
	USD float64
	// ComputedUSD is tokens × price for the whole row.
	ComputedUSD float64
	// ProviderUSD is what the provider said it charged; nil when it said nothing.
	ProviderUSD *float64
	// Source is a persistence.CostSource* value, or "" for a cache hit.
	Source string
}

// atLeastZero counts a negative figure as none. An agent container reports its
// own usage, and a negative one would lower what the project's budget counts
// (GitHub #1586).
func (in Input) atLeastZero() Input {
	for _, n := range []*int{
		&in.PromptTokens, &in.CompletionTokens, &in.CacheCreationTokens, &in.CacheReadTokens,
		&in.Unreported.Prompt, &in.Unreported.Completion, &in.Unreported.CacheCreation, &in.Unreported.CacheRead,
	} {
		*n = max(*n, 0)
	}
	if in.CostUSD != nil && *in.CostUSD < 0 {
		in.CostUSD = nil // calculated from the tokens instead
	}
	return in
}

// Price is the one place a call's figures become a ledger cost.
func Price(p PricingTable, in Input) Cost {
	in = in.atLeastZero()
	var c Cost
	switch {
	case in.CostUSD != nil:
		c.ComputedUSD = *in.CostUSD
	case p != nil:
		c.ComputedUSD = p.CostUSDWithCache(in.Model, in.PromptTokens, in.CompletionTokens, in.CacheCreationTokens, in.CacheReadTokens)
	}
	c.USD = c.ComputedUSD
	if in.CacheHit {
		return c // reached no provider: nobody charged and nothing was priced
	}
	c.Source = persistence.CostSourceComputed
	if notional(p, in) {
		c.Source = persistence.CostSourceNotional
	}
	if in.ProviderCostUSD == nil || *in.ProviderCostUSD < 0 {
		return c
	}
	c.ProviderUSD = in.ProviderCostUSD
	c.USD = *in.ProviderCostUSD
	if in.Unreported == (Tokens{}) {
		c.Source = persistence.CostSourceProvider
		return c
	}
	if p != nil {
		u := in.Unreported
		c.USD += p.CostUSDWithCache(in.Model, u.Prompt, u.Completion, u.CacheCreation, u.CacheRead)
	}
	return c
}

// EffectiveCost is the figure spend counts for one call: the provider's when it
// sent one. For a caller that stores or caps a cost beside the ledger.
func EffectiveCost(computed float64, provider *float64) float64 {
	return Price(nil, Input{CostUSD: &computed, ProviderCostUSD: provider}).USD
}

// NotionalTable is a PricingTable that can say whether a model's price is
// notional: set when its entry says so either way.
type NotionalTable interface {
	Notional(model string) (notional, set bool)
}

// notional reports whether nobody bills for the model: its price entry says so,
// or else its recipient is this machine or a private address.
func notional(p PricingTable, in Input) bool {
	if t, ok := p.(NotionalTable); ok {
		if n, set := t.Notional(in.Model); set {
			return n
		}
	}
	// "local", or "<kind>:<host>" (chat.KindRecipient).
	if in.Recipient == "local" {
		return true
	}
	_, host, _ := strings.Cut(in.Recipient, ":")
	ip, err := netip.ParseAddr(host)
	return err == nil && (ip.Unmap().IsPrivate() || ip.IsLoopback())
}
