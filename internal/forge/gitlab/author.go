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
	level, err := p.accessLevel(ctx, repo, authorID)
	if err != nil || level < developerAccess {
		return false, false, err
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

// accessLevel is a user's role in repo, inherited membership included; 0 for
// who is not a member.
func (p *Provider) accessLevel(ctx context.Context, repo string, user int64) (int, error) {
	path := fmt.Sprintf("%s/members/all/%d", projectPath(repo), user)
	resp, body, err := p.call(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return 0, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return 0, nil
	default:
		return 0, forge.NewStatusError(who+": check author", resp.StatusCode, resp.Header, excerpt(body))
	}
	var m struct {
		AccessLevel int `json:"access_level"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return 0, fmt.Errorf("%s: parse member: %w", who, err)
	}
	return m.AccessLevel, nil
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
