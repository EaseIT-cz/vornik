package cli

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1004 finding 10 (design §12.49): report and compare say whether a
// cost holds default-rate calls.
func TestPricingLine1004(t *testing.T) {
	j := agentbench.Journal{}
	if !strings.Contains(pricingLine(j), "not checked") {
		t.Fatalf("unchecked: %q", pricingLine(j))
	}
	j.Manifest.PricingChecked = true
	if !strings.Contains(pricingLine(j), "every observed model is in the table") {
		t.Fatalf("all priced: %q", pricingLine(j))
	}
	j.Manifest.UnpricedModels = []string{"route/odd-model"}
	if l := pricingLine(j); !strings.Contains(l, "default rate") || !strings.Contains(l, "route/odd-model") {
		t.Fatalf("unpriced: %q", l)
	}
}
