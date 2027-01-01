package api

import (
	"context"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/forge"
)

// GitHub #1180 (github-app-channel design, amendment 2026-12-19): the gate's
// bounds on forge_set_customer_line. The provider double records the line and
// the notice; "present" makes it answer as an issue that already has a line.

type customerLineProvider struct {
	*groomTestProvider
	lines   []string
	notices []string
	present bool
}

func (p *customerLineProvider) PrependCustomerLine(_ context.Context, _ string, _ int, line, notice string) error {
	if p.present {
		return forge.ErrCustomerLinePresent
	}
	p.writes++
	p.lines = append(p.lines, line)
	p.notices = append(p.notices, notice)
	return nil
}

type customerLineResolver struct{ p *customerLineProvider }

func (r customerLineResolver) ForgeProvider(context.Context, string) (forge.ForgeProvider, error) {
	return r.p, nil
}

func customerLineServer(t *testing.T) (*Server, *customerLineProvider) {
	t.Helper()
	s, g, _ := groomServer(t)
	p := &customerLineProvider{groomTestProvider: g}
	s.forgeIssueResolver = customerLineResolver{p}
	iss := &s.projectRegistry.GetProject("p").Forge.Issues
	iss.CustomerLinesEnabled, iss.MaxCustomerLinesPerRun = true, 2
	prev := s.agentRoleAllowlistForTest
	s.agentRoleAllowlistForTest = func(ctx context.Context, r string) (agenttools.Allowlist, mcpGapReason) {
		names, gap := prev(ctx, r)
		names.Role = append(names.Role, "forge_set_customer_line")
		return names, gap
	}
	return s, p
}

const okLine = `{"operation":"set_customer_line","repo":"o/r","number":1,"line":"Your assistant answers faster."}`

func TestCustomerLineGate_WritesTheLineWithTheNotice_1180(t *testing.T) {
	s, p := customerLineServer(t)
	before := testutil.ToFloat64(forgeGroomingWrites.WithLabelValues("p", "customer_line"))
	resp := decodeQueryResp(t, issueCall(s, okLine))
	if resp.Refusal != "" || len(p.lines) != 1 || p.lines[0] != "Your assistant answers faster." {
		t.Fatalf("refusal %q, lines %v", resp.Refusal, p.lines)
	}
	if p.notices[0] != publicationNoticeText() {
		t.Errorf("the line must carry the Art 50 publication notice inline: %q", p.notices[0])
	}
	if got := testutil.ToFloat64(forgeGroomingWrites.WithLabelValues("p", "customer_line")) - before; got != 1 {
		t.Errorf("an applied line counts as kind customer_line: %v", got)
	}
}

func TestCustomerLineGate_Refusals_1180(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		mut              func(*Server, *customerLineProvider)
	}{
		{"switch off", okLine, "customer_lines_enabled", func(s *Server, _ *customerLineProvider) {
			s.projectRegistry.GetProject("p").Forge.Issues.CustomerLinesEnabled = false
		}},
		{"a mention", `{"operation":"set_customer_line","repo":"o/r","number":1,"line":"ask @x"}`, "@", nil},
		{"a link", `{"operation":"set_customer_line","repo":"o/r","number":1,"line":"see https://e.org"}`, "link", nil},
		{"an issue reference", `{"operation":"set_customer_line","repo":"o/r","number":1,"line":"fixes #3"}`, "reference", nil},
		{"two lines", `{"operation":"set_customer_line","repo":"o/r","number":1,"line":"a\nb"}`, "one line", nil},
		{"over 200", `{"operation":"set_customer_line","repo":"o/r","number":1,"line":"` + strings.Repeat("a", 201) + `"}`, "200", nil},
		{"unsafe", `{"operation":"set_customer_line","repo":"o/r","number":1,"line":"AKIAIOSFODNN7EXAMPLE"}`, "safety", nil},
		{"already has a line", okLine, "already has a customer line", func(_ *Server, p *customerLineProvider) { p.present = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p := customerLineServer(t)
			if tc.mut != nil {
				tc.mut(s, p)
			}
			resp := decodeQueryResp(t, issueCall(s, tc.body))
			if !strings.Contains(resp.Refusal, tc.want) || p.writes != 0 {
				t.Fatalf("refusal %q (want %q), writes %d", resp.Refusal, tc.want, p.writes)
			}
		})
	}
}

func TestCustomerLineGate_CapAndDryRun_1180(t *testing.T) {
	s, p := customerLineServer(t)
	for i := 0; i < 2; i++ {
		if resp := decodeQueryResp(t, issueCall(s, okLine)); resp.Refusal != "" {
			t.Fatalf("line %d: %q", i, resp.Refusal)
		}
	}
	if resp := decodeQueryResp(t, issueCall(s, okLine)); !strings.Contains(resp.Refusal, "max_customer_lines_per_run") || len(p.lines) != 2 {
		t.Fatalf("the third line must be refused at the cap of 2: %q, lines %d", resp.Refusal, len(p.lines))
	}

	s, p = customerLineServer(t)
	s.projectRegistry.GetProject("p").Forge.Issues.DryRun = true
	w := issueCall(s, okLine)
	if resp := decodeQueryResp(t, w); resp.Refusal != "" || !strings.Contains(w.Body.String(), "dry_run") || p.writes != 0 {
		t.Fatalf("dry_run: refusal %q, writes %d, body %s", resp.Refusal, p.writes, w.Body.String())
	}
}
