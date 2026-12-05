package agentbench

import (
	"fmt"
	"os"
	"sort"

	"vornik.io/vornik/internal/pricing"
)

// UnpricedModels returns the observed models (the arm's role-to-model map,
// in the spellings the daemon recorded) that the pricing table at path does
// not list, so their calls were priced at the table's fallback rate (GitHub
// #1004, agent-quality benchmark design §12.49). It uses the daemon's own
// lookup. A missing file is an error: pricing.Load would read it as an
// empty table and report every model unpriced or, worse, hide the miss.
func UnpricedModels(path string, models map[string]string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("pricing table: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("pricing table %s is a directory", path)
	}
	table, err := pricing.Load(path)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range models {
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		if _, known := table.Lookup(m); !known {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out, nil
}

// unionSorted merges two sorted-or-not string sets into one sorted set.
func unionSorted(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string(nil), a...), b...) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
