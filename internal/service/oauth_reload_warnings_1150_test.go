package service

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
)

// GitHub #1150 C2b-F10 (found at review, the 2026.12.4 audit): the #1112
// OAuth member warnings were logged at start only, though companion.oauth is
// read live, so a reload that added a broken entry warned nobody until a
// restart. A hot reload now logs them too.
func TestApplyHotConfig_LogsOAuthMemberWarnings_1150(t *testing.T) {
	var buf bytes.Buffer
	staged := &config.Config{}
	staged.Companion.OAuth.MemberProjects = []config.CompanionOAuthMemberDefault{{Project: "alpha"}}
	c := &Container{Logger: zerolog.New(&buf), stagedConfig: staged}
	c.applyHotConfig()
	if !strings.Contains(buf.String(), "companion.oauth: alpha") {
		t.Fatalf("a reload must name the broken OAuth entry; log:\n%s", buf.String())
	}
}
