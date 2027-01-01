package chat

import (
	"encoding/json"
	"strings"
)

// The cost a provider reports for a call (GitHub #1240, ledger-completeness
// design, amendment 2026-12-23). OpenRouter is the only supported provider that
// documents one.

// providerCost reads the cost from a reply body or a stream chunk. Nil when the
// server is not OpenRouter: elsewhere the unit of `cost` is unknown.
func (c *Client) providerCost(body []byte) *float64 {
	if !c.openRouterCaching && !isOpenRouterHost(endpointHost(c.endpoint)) {
		return nil
	}
	return openRouterCost(body)
}

func isOpenRouterHost(host string) bool {
	host = strings.ToLower(host)
	return host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai")
}

// openRouterCost is what one OpenRouter reply says the call cost, in USD
// (1 credit = 1 USD). With the caller's own vendor key (BYOK) `cost` is only
// OpenRouter's fee and the vendor's charge is added; when that charge is not
// given, or the reply does not say whose key was used and the fee is below the
// vendor's charge, the cost of the call is unknown.
func openRouterCost(body []byte) *float64 {
	var reply struct {
		Usage struct {
			Cost        *float64 `json:"cost"`
			IsBYOK      *bool    `json:"is_byok"`
			CostDetails struct {
				Upstream *float64 `json:"upstream_inference_cost"`
			} `json:"cost_details"`
		} `json:"usage"`
	}
	// Its own decode: a cost of an unexpected shape loses the cost, not the reply.
	if err := json.Unmarshal(body, &reply); err != nil {
		return nil
	}
	u := reply.Usage
	upstream := u.CostDetails.Upstream
	if u.Cost == nil || *u.Cost < 0 {
		return nil
	}
	cost := *u.Cost
	switch {
	case u.IsBYOK != nil && *u.IsBYOK:
		if upstream == nil || *upstream < 0 {
			return nil
		}
		cost += *upstream
	case u.IsBYOK == nil && upstream != nil && *upstream > cost:
		return nil
	}
	return &cost
}
