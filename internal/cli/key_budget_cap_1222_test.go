package cli

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #1222: `vornikctl key update --budget-usd N | --no-budget-cap`
// changes a key's spending cap through PUT .../keys/{kid}/budget.
func TestRunKeyUpdate1222_BudgetCap(t *testing.T) {
	cases := []struct {
		name string
		set  func()
		want any // the budgetCapUsd sent: a number, or nil
		out  string
	}{
		{"set", func() { keyUpdateBudgetUSD = 40 }, 40.0, "cap 40.00 USD"},
		{"clear", func() { keyUpdateNoBudgetCap = true }, nil, "no cap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				capUSD, _ := gotBody["budgetCapUsd"].(float64)
				resp := map[string]any{"id": "k-1", "budgetCapUsd": nil, "budgetSpentUsd": 3.5}
				if gotBody["budgetCapUsd"] != nil {
					resp["budgetCapUsd"] = capUSD
				}
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer srv.Close()
			t.Setenv("VORNIK_API_URL", srv.URL)
			keyCov_reset()
			keyProject = "proj-a"
			tc.set()
			out, err := captureStdoutFunc(t, func() error { return runKeyUpdate(keyUpdateCmd, []string{"k-1"}) })
			if err != nil {
				t.Fatal(err)
			}
			if gotPath != "/api/v1/projects/proj-a/keys/k-1/budget" {
				t.Fatalf("path %q", gotPath)
			}
			if v, ok := gotBody["budgetCapUsd"]; !ok || v != tc.want {
				t.Fatalf("budgetCapUsd sent %v (present %v), want %v", v, ok, tc.want)
			}
			if !strings.Contains(out, tc.out) || !strings.Contains(out, "spent 3.50 USD") {
				t.Fatalf("output: %s", out)
			}
		})
	}
}

func TestRunKeyUpdate1222_BudgetCapRefusals(t *testing.T) {
	t.Setenv("VORNIK_API_URL", "http://127.0.0.1:1") // no traffic expected
	for name, set := range map[string]func(){
		"both":         func() { keyUpdateBudgetUSD = 5; keyUpdateNoBudgetCap = true },
		"with push":    func() { keyUpdateBudgetUSD = 5; keyUpdateAllowPush = true },
		"not finite":   func() { keyUpdateBudgetUSD = math.Inf(1) },
		"zero (unset)": func() { keyUpdateBudgetUSD = -2 },
	} {
		keyCov_reset()
		keyProject = "p"
		set()
		if err := runKeyUpdate(keyUpdateCmd, []string{"k-1"}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
