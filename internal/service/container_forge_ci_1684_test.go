package service

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/registry"
)

type ciPermissionProvider1684 struct {
	forge.ForgeProvider
	forge.CIReader
	err    error
	checks int
}

func (p *ciPermissionProvider1684) VerifyPushAccess(context.Context) error { return nil }
func (p *ciPermissionProvider1684) VerifyCIAccess(context.Context) error {
	p.checks++
	return p.err
}

// GitHub #1684: VerifyCIAccess promised to run at the start and nothing called
// it, so a missing permission showed only when the first CI run had finished.
func TestVerifyForgeCIAccessAtStart_1684(t *testing.T) {
	for name, tc := range map[string]struct {
		enabled    bool
		err        error
		wantChecks int
		wantLog    string
	}{
		"permission missing": {true, errors.New("refused"), 1, "CI results NOT readable"},
		"permission granted": {true, nil, 1, "CI results readable"},
		"CI not switched on": {false, errors.New("refused"), 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			reg := registry.New()
			proj := &registry.Project{ID: "proj-ci", Forge: registry.ProjectForge{Provider: "github", CI: registry.ProjectForgeCI{Enabled: tc.enabled}}}
			registry.SeedForTest(reg, map[string]*registry.Project{proj.ID: proj})
			p := &ciPermissionProvider1684{err: tc.err}
			cfg, _ := proj.ResolveForge()
			r := &forgeProviderResolver{projects: reg, cache: map[string]cachedForgeProvider{proj.ID: {cfg: cfg, p: p}}}
			var buf bytes.Buffer
			c := &Container{Registry: reg, Logger: zerolog.New(&buf)}
			c.verifyForgePermissions(context.Background(), r)
			if p.checks != tc.wantChecks {
				t.Fatalf("%d checks, want %d", p.checks, tc.wantChecks)
			}
			var line string
			for _, l := range strings.Split(buf.String(), "\n") {
				if strings.Contains(l, "CI results") {
					line = l
				}
			}
			if tc.wantLog == "" {
				if line != "" {
					t.Fatalf("a project without CI ingestion was reported: %s", line)
				}
				return
			}
			if !strings.Contains(line, tc.wantLog) || !strings.Contains(line, `"project_id":"proj-ci"`) {
				t.Fatalf("log %q, want %q with the project", line, tc.wantLog)
			}
			if tc.err != nil && (!strings.Contains(line, `"level":"warn"`) || !strings.Contains(line, "Actions permission (read)") || !strings.Contains(line, "refused")) {
				t.Fatalf("the warning does not name the permission and the reason: %s", line)
			}
		})
	}
}
