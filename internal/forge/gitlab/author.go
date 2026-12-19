package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"vornik.io/vornik/internal/forge"
)

// developerAccess is GitLab's Developer role, the least that may run a
// review (forge-provider-design.md §10.1.2).
const developerAccess = 30

// CheckAuthor reports whether a comment's author has standing in repo:
// member access level Developer or more (GET members/all/:id, which counts
// inherited group membership), and whether the author is a bot (the user's
// bot field, or a project or group access token's username). A 404 from
// members means "not a member": untrusted, no error, and no second call.
// Any other failure is an error, and the caller refuses: it fails closed
// (GitHub #1134).
func (p *Provider) CheckAuthor(ctx context.Context, repo string, authorID int64) (bool, bool, error) {
	// Vornik's own notes, whatever the token's user is called (review f6f6
	// B1): a reply must never start another.
	self, err := p.selfID(ctx)
	if err != nil {
		return false, false, err
	}
	if authorID == self {
		return false, true, nil
	}
	path := fmt.Sprintf("%s/members/all/%d", projectPath(repo), authorID)
	resp, body, err := p.call(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return false, false, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return false, false, nil
	default:
		return false, false, forge.NewStatusError(who+": check author", resp.StatusCode, resp.Header, excerpt(body))
	}
	var m struct {
		AccessLevel int `json:"access_level"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return false, false, fmt.Errorf("%s: parse member: %w", who, err)
	}
	if m.AccessLevel < developerAccess {
		return false, false, nil
	}
	var u struct {
		Username string `json:"username"`
		Bot      bool   `json:"bot"`
	}
	if _, err := p.getJSON(ctx, "read author", fmt.Sprintf("/users/%d", authorID), nil, &u); err != nil {
		return false, false, err
	}
	return true, u.Bot || isProjectBotName(u.Username), nil
}

// selfID is the token's own user id, read once from GET /user. Only a
// successful read is cached, so a transient failure is retried next time.
func (p *Provider) selfID(ctx context.Context) (int64, error) {
	p.selfMu.Lock()
	defer p.selfMu.Unlock()
	if p.self != 0 {
		return p.self, nil
	}
	var u struct {
		ID int64 `json:"id"`
	}
	if _, err := p.getJSON(ctx, "read token user", "/user", nil, &u); err != nil {
		return 0, err
	}
	if u.ID == 0 {
		return 0, fmt.Errorf("%s: the token's user has no id", who)
	}
	p.self = u.ID
	return p.self, nil
}

var _ forge.AuthorChecker = (*Provider)(nil)
