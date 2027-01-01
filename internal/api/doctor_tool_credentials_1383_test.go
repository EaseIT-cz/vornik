package api

import (
	"fmt"
	"strings"
	"testing"
)

// GitHub #1383: a mapping that covers no tool of its server was valid, did
// nothing, and nothing said so.
func TestDoctor1383_ToolCredentialNames(t *testing.T) {
	offered := []string{"mcp__pages__publish_page", "mcp__pages__list", "mcp__pages__list", "mcp__mail__send"}
	var many []string
	for i := range 12 {
		many = append(many, fmt.Sprintf("mcp__pages__t%02d", i))
	}
	for name, tc := range map[string]struct {
		mappings, offered []string
		status            string
		has, hasNot       []string
	}{
		"covers one":        {[]string{"mcp__pages__publish_"}, offered, "OK", []string{"1 of 1"}, nil},
		"covers none":       {[]string{"mcp__pages__publisher", "mcp__mail__send"}, offered, "WARNING", []string{`"mcp__pages__publisher"`, "mcp__pages__list, mcp__pages__publish_page.", "2 of 2"}, []string{"mcp__mail__send"}},
		"long list":         {[]string{"mcp__pages__publish"}, many, "WARNING", []string{"mcp__pages__t09 and 2 more"}, []string{"mcp__pages__t10"}},
		"server not there":  {[]string{"mcp__other__x"}, offered, "SKIPPED", []string{"0 of 1", "not compared", "mcp__other__x"}, nil},
		"one not compared":  {[]string{"mcp__other__x", "mcp__mail__send"}, offered, "OK", []string{"1 of 2", "not compared", "mcp__other__x"}, nil},
		"nothing connected": {[]string{"mcp__pages__publish"}, nil, "SKIPPED", []string{"0 of 1"}, nil},
		"nothing mapped":    {nil, offered, "OK", []string{"is empty"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := &DoctorHandlers{}
			h.SetToolCredentialSource(func() ([]string, []string) { return tc.mappings, tc.offered })
			c := h.checkToolCredentialNames()
			text := c.Message + "\n" + strings.Join(c.Items, "\n")
			if c.Status != tc.status {
				t.Errorf("status %s, want %s: %s", c.Status, tc.status, text)
			}
			for _, s := range tc.has {
				if !strings.Contains(text, s) {
					t.Errorf("missing %q in %q", s, text)
				}
			}
			for _, s := range tc.hasNot {
				if strings.Contains(text, s) {
					t.Errorf("%q must not be in %q", s, text)
				}
			}
		})
	}
	if c := (&DoctorHandlers{}).checkToolCredentialNames(); c.Status != "SKIPPED" {
		t.Errorf("not wired: %s", c.Status)
	}
}
