package github

import "context"

// withMark appends the Art 50(2) mark (forge.AIMarking, shared with the
// GitLab provider since GitHub #1133).
func (p *Provider) withMark(ctx context.Context, body string) string {
	return p.WithMark(ctx, body, "github")
}
