package approverdevice

import (
	"net/http"
	"strings"
	"testing"
)

// GitHub #1060 (agent-administered design §19.14.12, broker write-actions
// amendment 2026-12-10): the Connectors and Standing approvals pages were
// empty on the reference host and never said why. The Connectors header also
// claimed Vornik ships reviewed connectors, which it does not.

func TestConnectorPage_EmptySaysHowOneAppears_1060(t *testing.T) {
	_, p, phone := connectorFixture(t)
	p.empty = true
	res, body := phone.do(http.MethodGet, "/ui/approve/connectors", nil, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list: %d", res.StatusCode)
	}
	for _, want := range []string{"the operator of this Vornik has reviewed", "Vornik ships none", "connector.yaml", "reloading the config"} {
		if !strings.Contains(body, want) {
			t.Errorf("the empty Connectors page lacks %q", want)
		}
	}
	if strings.Contains(body, "Vornik ships, each reviewed before release") {
		t.Error("the header still claims Vornik ships reviewed connectors")
	}
}

func TestStandingPage_EmptySaysWhenOneIsOffered_1060(t *testing.T) {
	f, _, phone := grantFixture(t)
	f.svc.SetStandingPages(&fakeStanding{views: []StandingView{}})
	res, body := phone.do(http.MethodGet, "/ui/approve/standing", nil, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("standing page: %d", res.StatusCode)
	}
	for _, want := range []string{"No standing approvals.", "whose workflow allows it", "to the same address"} {
		if !strings.Contains(body, want) {
			t.Errorf("the empty Standing page lacks %q", want)
		}
	}
}
