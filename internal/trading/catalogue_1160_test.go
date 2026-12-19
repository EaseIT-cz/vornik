package trading

import (
	"os"
	"strings"
	"testing"
)

// The catalogue in code and the table in its design name the same
// strategies at the same stages (GitHub #1160). The Community export ships
// no design directory, so the comparison is skipped there.
func TestCatalogue_MatchesItsDesignTable(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Catalogue {
		if s.ID == "" || s.Kind == "" || s.Stage == "" || s.Rule == "" || s.Evidence == "" || s.Switch == "" || seen[s.ID] {
			t.Errorf("catalogue row %+v is incomplete or repeated", s)
		}
		seen[s.ID] = true
		if (s.Stage == "rejected") != (s.Switch == "none") {
			t.Errorf("%s: only a rejected strategy has no switch", s.ID)
		}
	}
	if Catalogue[0].ID != "hold_refresh" || Catalogue[0].Kind != "baseline" {
		t.Error("the baseline is the first row")
	}
	raw, err := os.ReadFile("../../https://docs.vornik.io")
	if err != nil {
		t.Skip("no design directory in this tree")
	}
	rows := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) >= 6 && strings.HasPrefix(strings.TrimSpace(cells[1]), "`") {
			rows[strings.Trim(strings.TrimSpace(cells[1]), "`")] = strings.TrimSpace(cells[3])
		}
	}
	if len(rows) != len(Catalogue) {
		t.Errorf("the design table has %d strategies, the catalogue %d", len(rows), len(Catalogue))
	}
	for _, s := range Catalogue {
		if rows[s.ID] != s.Stage {
			t.Errorf("%s: stage %q in code, %q in the design", s.ID, s.Stage, rows[s.ID])
		}
	}
}
