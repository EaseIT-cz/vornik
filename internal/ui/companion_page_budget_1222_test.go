package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/listener"
)

// GitHub #1222 (per-project API keys design, amendment 2026-12-21; operator
// request 2026-12-21: customers could not change a key's spending cap). The
// companion page takes the cap at minting, shows cap, spend and remaining,
// and changes the cap through PUT .../keys/{kid}/budget.
func TestCompanionPage1222_TheCapField(t *testing.T) {
	rec := httptest.NewRecorder()
	companionServer(true, true).Handler().ServeHTTP(rec, companionPageRequest(auth.RoleTenantAdmin, listener.Public))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`id="companion-budget"`, `value="25"`, "<th>Spending</th>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
}

func TestCompanionPage1222_TheScriptSendsAndChangesTheCap(t *testing.T) {
	b, err := staticFS.ReadFile("static/companion.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{
		"budgetCapUsd: mintCap()", // the cap the person gave, not a constant
		"'/budget'",               // the change route
		"budgetSpentUsd",          // the spend the gate counts
		"over the cap",            // remaining is never shown below 0
		"JSON.stringify({ budgetCapUsd: next })",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("companion.js does not contain %q", want)
		}
	}
	if strings.Contains(js, "budgetCapUsd: 25") {
		t.Error("companion.js still mints with a fixed cap")
	}
}
