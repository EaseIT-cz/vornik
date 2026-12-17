package api

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// LLD 25 F8, the guide check: the public connector guide's table of apps
// and settings (docs/public/guides/connectors.md, between the
// connector-table markers) must match the conformance profiles, both ways,
// so the guide never promises an app the suite does not pass, never omits
// a setting an app needs, and never states a reported behaviour as
// documented.

const connectorGuidePath = "../../docs/public/guides/connectors.md"

// guideRow is one row of the guide's table: app, registers by, settings
// needed, basis.
type guideRow struct{ registers, settings, basis string }

func readConnectorGuideTable(t *testing.T, path string) map[string]guideRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read the connector guide: %v", err)
	}
	s := string(b)
	start := strings.Index(s, "<!-- connector-table:start -->")
	end := strings.Index(s, "<!-- connector-table:end -->")
	if start < 0 || end < start {
		t.Fatal("the connector guide has no connector-table markers")
	}
	rows := map[string]guideRow{}
	for _, line := range strings.Split(s[start:end], "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| App ") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 4 {
			t.Fatalf("a connector-table row has %d cells, want 4: %q", len(cells), line)
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if _, dup := rows[cells[0]]; dup {
			t.Fatalf("the connector table lists %q twice", cells[0])
		}
		rows[cells[0]] = guideRow{registers: cells[1], settings: cells[2], basis: cells[3]}
	}
	return rows
}

// guideRowFor is what the guide must say about a profile.
func guideRowFor(p conformanceProfile) guideRow {
	r := guideRow{registers: "dynamic registration", basis: p.evidence}
	if p.cimd {
		r.registers = "metadata document"
	}
	if p.byHand {
		r.registers = "registered by hand"
	}
	var settings []string
	if p.loopback {
		settings = append(settings, "`allow_loopback_redirects: true`")
	}
	if p.preset != "" {
		settings = append(settings, "`redirect_presets: ["+p.preset+"]`")
	}
	r.settings = "none"
	if len(settings) > 0 {
		r.settings = strings.Join(settings, "; ")
	}
	return r
}

// connectorGuideDrift lists every way the guide's rows differ from the
// profiles; empty means they match.
func connectorGuideDrift(rows map[string]guideRow) []string {
	var drift []string
	seen := map[string]bool{}
	for _, p := range conformanceProfiles {
		seen[p.name] = true
		got, ok := rows[p.name]
		if !ok {
			drift = append(drift, "the guide does not list "+p.name+", which the conformance suite signs in as")
			continue
		}
		if want := guideRowFor(p); got != want {
			drift = append(drift, fmt.Sprintf("the guide's row for %s is %+v, want %+v (from its conformance profile)", p.name, got, want))
		}
	}
	for name := range rows {
		if !seen[name] {
			drift = append(drift, "the guide lists "+name+", which no conformance profile signs in as")
		}
	}
	return drift
}

func TestConnectorGuide_TableMatchesTheConformanceProfiles(t *testing.T) {
	for _, d := range connectorGuideDrift(readConnectorGuideTable(t, connectorGuidePath)) {
		t.Error(d)
	}
}

// The check itself must catch a drifted guide: a missing setting, an extra
// app and a reported behaviour stated as documented each fail it.
func TestConnectorGuide_CheckCatchesDrift(t *testing.T) {
	b, err := os.ReadFile(connectorGuidePath)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(string) string{
		"missing setting": func(s string) string {
			return strings.Replace(s, "| Gemini CLI | dynamic registration | `allow_loopback_redirects: true` |", "| Gemini CLI | dynamic registration | none |", 1)
		},
		"reported stated as documented": func(s string) string {
			return strings.Replace(s, "| VS Code | metadata document | `allow_loopback_redirects: true` | reported |", "| VS Code | metadata document | `allow_loopback_redirects: true` | documented |", 1)
		},
		// GitHub #1111: the Home Assistant row missing, or its by-hand
		// registration stated as dynamic, each fail the check.
		"missing app": func(s string) string {
			return strings.Replace(s, "| Home Assistant | registered by hand | `redirect_presets: [home-assistant]` | reported |\n", "", 1)
		},
		"by-hand registration stated as dynamic": func(s string) string {
			return strings.Replace(s, "| Home Assistant | registered by hand |", "| Home Assistant | dynamic registration |", 1)
		},
		"extra app": func(s string) string {
			return strings.Replace(s, "<!-- connector-table:end -->", "| Windsurf | dynamic registration | none | reported |\n<!-- connector-table:end -->", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			mutated := mutate(string(b))
			if mutated == string(b) {
				t.Fatal("the mutation did not apply; the guide's table changed shape")
			}
			path := filepath.Join(t.TempDir(), "connectors.md")
			if err := os.WriteFile(path, []byte(mutated), 0o600); err != nil {
				t.Fatal(err)
			}
			if len(connectorGuideDrift(readConnectorGuideTable(t, path))) == 0 {
				t.Fatalf("the check passed a guide with a %s", name)
			}
		})
	}
}
