package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/netguard"
	"vornik.io/vornik/internal/persistence"
)

// OAuth Client ID Metadata Documents (CIMD; LLD 25 F6, GitHub #1033 item
// 4). A client whose client_id is an https URL describes itself in the
// JSON document at that URL; Vornik fetches it, checks it, and keeps it as
// an ordinary client row keyed by the URL.

const (
	cimdMaxIDBytes  = 512
	cimdMaxDocBytes = 5 << 10
	cimdTimeout     = 5 * time.Second
	cimdRefetch     = 10 * time.Minute
)

// isCIMDClientID reports whether id is a metadata-document client_id: an
// https URL with a host and a path, no fragment, no query, no user info, at
// most 512 bytes.
func isCIMDClientID(id string) bool {
	if len(id) > cimdMaxIDBytes || !strings.HasPrefix(id, "https://") {
		return false
	}
	u, err := url.Parse(id)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		u.Path != "" && u.Path != "/"
}

// cimdHost is the host (with its port, when the URL names one) a
// metadata-document client's description came from, shown on the consent
// page, so the person sees exactly what was fetched (review 79f0 F6).
func cimdHost(id string) string {
	if u, err := url.Parse(id); err == nil {
		return u.Host
	}
	return ""
}

// cimdClient returns the HTTP client for document fetches: the netguard
// client (public addresses only, dialled directly) with no redirects at all
// and the fetch timeout. Tests replace it through Server.cimdHTTPClient.
func (s *Server) cimdClient() *http.Client {
	if s.cimdHTTPClient != nil {
		return s.cimdHTTPClient
	}
	c := netguard.NewGuardedClient(cimdTimeout)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// errCIMD is a document refusal; its text is safe to show on the page.
type errCIMD struct{ msg string }

func (e errCIMD) Error() string { return e.msg }

// fetchCIMD fetches and checks a client's metadata document.
func (s *Server) fetchCIMD(ctx context.Context, id string) (name string, redirects []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, cimdTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return "", nil, errCIMD{"the address is not a valid URL"}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.cimdClient().Do(req)
	if err != nil {
		return "", nil, errCIMD{"the address could not be reached"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil, errCIMD{fmt.Sprintf("the address answered %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, cimdMaxDocBytes+1))
	if err != nil {
		return "", nil, errCIMD{"the description could not be read"}
	}
	if len(body) > cimdMaxDocBytes {
		return "", nil, errCIMD{"the description is larger than 5 KiB"}
	}
	var doc struct {
		ClientID                string   `json:"client_id"`
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		// TokenEndpointAuthMethodsSupported lets a client that prefers a
		// confidential method say it can also sign in as a public one
		// (ChatGPT, GitHub #1172).
		TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", nil, errCIMD{"the description is not a JSON object"}
	}
	switch {
	case doc.ClientID != id:
		return "", nil, errCIMD{"the description names a different client_id"}
	case strings.TrimSpace(doc.ClientName) == "":
		return "", nil, errCIMD{"the description has no client_name"}
	case len(doc.RedirectURIs) == 0:
		return "", nil, errCIMD{"the description lists no redirect_uris"}
	case !publicClientDoc(doc.TokenEndpointAuthMethod, doc.TokenEndpointAuthMethodsSupported):
		return "", nil, errCIMD{"only public clients may sign in (token_endpoint_auth_method none)"}
	}
	return capRunes(strings.TrimSpace(doc.ClientName), oauthClientNameMax), doc.RedirectURIs, nil
}

// cimdClientRow returns the client row for a metadata-document client_id,
// fetching the document when the row is missing or older than the refetch
// window. The caller still checks the redirect URI against the row and the
// live allowlist.
func (s *Server) cimdClientRow(ctx context.Context, id string, o *config.CompanionOAuthConfig, now time.Time) (*persistence.OAuthClient, error) {
	row, err := s.companionOAuth.GetOAuthClient(ctx, id)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return nil, err
	}
	if row != nil && row.FetchedAt != nil && now.Sub(*row.FetchedAt) < cimdRefetch {
		return row, nil
	}
	name, redirects, err := s.fetchCIMD(ctx, id)
	if err != nil {
		return nil, err
	}
	// Only the redirects the operator allows are stored, so a stored row
	// never carries an address the allowlist refused (security review
	// 2026-12-06); authorize still checks the live allowlist every time.
	var allowed []string
	for _, u := range redirects {
		if redirectAllowed(u, o) {
			allowed = append(allowed, u)
		}
	}
	if len(allowed) == 0 {
		return nil, errCIMD{"none of its redirect addresses is allowed on this Vornik"}
	}
	c := persistence.OAuthClient{ID: id, Name: name, RedirectURIs: allowed, CreatedAt: now, FetchedAt: &now}
	if err := s.companionOAuth.UpsertOAuthDocumentClient(ctx, c); err != nil {
		return nil, err
	}
	return s.companionOAuth.GetOAuthClient(ctx, id)
}

// publicClientDoc reports whether a metadata document's client can sign in
// as a public client, the only kind this server accepts (its metadata
// offers token_endpoint_auth_methods_supported ["none"]): its method is
// none or unset, or its supported methods include none (LLD 25, CIMD step
// 4, amended for GitHub #1172). ChatGPT declares private_key_jwt and
// supports none, so the shared method is none and it signs in with PKCE.
func publicClientDoc(method string, supported []string) bool {
	if method == "" || method == "none" {
		return true
	}
	return slices.Contains(supported, "none")
}
