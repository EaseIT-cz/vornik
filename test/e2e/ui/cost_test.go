//go:build e2e_ui

package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// The shop's total on the page is the sum of what the daemon recorded for it.
func TestCostPage(t *testing.T) {
	example(t)
	b := journey(t, testbed.Administrator, desktop)
	testbed.Until(t, "the page to show the shop's cost", 30*time.Second, func() string {
		var cost float64
		if err := b.w.DB(t).QueryRow("SELECT sum(cost_usd) FROM task_llm_usage WHERE project_id = ?", testbed.Shop).Scan(&cost); err != nil || cost < 0.01 || cost >= 1 {
			t.Fatalf("the shop cost %v, %v; the example's cost is between a cent and a dollar", cost, err)
		}
		b.visit("/ui/spend?project=" + testbed.Shop)                                                                                 // again: a mission may have worked since
		want, text := fmt.Sprintf("$%.3f", cost), js[string](b, `document.querySelector('#spend-results p.tabular-nums').innerText`) // the first card: the total
		if strings.TrimSpace(text) == want {
			return ""
		}
		return fmt.Sprintf("the total %s, want %s", text, want)
	})
}
