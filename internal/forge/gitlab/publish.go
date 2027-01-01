package gitlab

import (
	"context"
	"regexp"
	"strings"

	"vornik.io/vornik/internal/forge"
)

// quickAction is a line that GitLab would obey: /merge, /ready, /approve …
var quickAction = regexp.MustCompile(`(?m)^([^\S\n]*)/([A-Za-z_]+)([^\S\n]|$)`)

// publish is a text as the provider posts it, with the AI mark. GitLab runs a
// quick action in a description or comment with the rights of the token, and
// the text can be a model's or a stranger's, so a backslash makes such a line
// plain text. Code blocks too: a text could end one where only GitLab sees it
// (GitHub #1137, forge-provider-design.md §10.5a).
func (p *Provider) publish(ctx context.Context, body string) string {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	return p.WithMark(ctx, quickAction.ReplaceAllString(body, `$1\/$2$3`), forge.ProviderGitLab)
}
