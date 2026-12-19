package forge

import (
	"context"
	"strings"
	"sync"

	"vornik.io/vornik/internal/aimark"
)

// AIMarking signs EU AI Act Art 50(2) marks on bodies a forge provider
// posts (GitHub #117; Art 50 design §14.8 B, rows 1, 2, 4, 7). Embedded by
// every provider, so GitHub and GitLab mark the same way (GitHub #1133).
// The zero value marks nothing.
type AIMarking struct {
	mu sync.Mutex
	m  *aimark.Marker
}

// SetAIMarker sets the marker. Nil marks nothing.
func (a *AIMarking) SetAIMarker(m *aimark.Marker) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.m = m
}

// WithMark appends the hidden signed mark to a body Vornik posts:
// "\n\n<!-- vornik-ai-mark: <compact> -->", the mark over body as given (a
// verifier strips that line, and the blank line before it, and hashes the
// rest). channel names the forge ("github", "gitlab"). A blank body, or no
// marker, is returned unchanged; a failed mark never withholds the post.
func (a *AIMarking) WithMark(ctx context.Context, body, channel string) string {
	a.mu.Lock()
	m := a.m
	a.mu.Unlock()
	if m == nil || strings.TrimSpace(body) == "" {
		return body
	}
	compact, _, _ := m.New(ctx, []byte(body), channel, "")
	if compact == "" {
		return body
	}
	return body + aimark.HiddenComment(compact)
}
