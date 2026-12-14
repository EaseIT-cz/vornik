package companionauth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Loader reads key-file content with the bridge's ownership and mode checks
// (agentbridge.LoadKey); a seam so this package does not import the bridge.
type Loader func(path string) (string, error)

// Token returns what to present as the bearer: the key itself for a key
// file, or a current access token for a sign-in, refreshed under the file's
// lock when 60 seconds or less remain.
func Token(ctx context.Context, path string, load Loader, hc *http.Client, now func() time.Time) (string, error) {
	unlock, err := lockFile(path)
	if err != nil {
		return "", err
	}
	defer unlock()
	if err := recoverNext(path); err != nil {
		return "", fmt.Errorf("recover %s.next: %w", path, err)
	}
	content, err := load(path)
	if err != nil {
		return "", err
	}
	if !IsOAuth(content) {
		return content, nil // a companion key, as before
	}
	f, err := Parse(content)
	if err != nil {
		return "", err
	}
	if f.AccessToken != "" && f.AccessExpiresAt.Sub(now()) > reuseWindow {
		return f.AccessToken, nil
	}
	var tr tokenResponse
	// No resource parameter: the server has one resource and fills it in,
	// and the URL this machine uses (localhost on the Vornik host itself)
	// need not be the server's public URL that the tokens name.
	status, err := postForm(ctx, hc, f.URL+"/oauth/token", url.Values{"grant_type": {"refresh_token"},
		"refresh_token": {f.RefreshToken}, "client_id": {f.ClientID}}, &tr)
	if err != nil {
		return "", fmt.Errorf("refresh the sign-in: %w", err)
	}
	if status != http.StatusOK || tr.AccessToken == "" || tr.RefreshToken == "" {
		return "", fmt.Errorf("the sign-in could not be refreshed (%s: %s); run vornikctl companion login again", tr.Error, tr.Description)
	}
	if tr.ExpiresIn <= 0 {
		// A lifetime of zero would refresh on every request (review 00ef F3).
		return "", fmt.Errorf("the server answered an access token with no lifetime (expires_in %d); run vornikctl companion login again", tr.ExpiresIn)
	}
	f.AccessToken, f.RefreshToken = tr.AccessToken, tr.RefreshToken
	f.AccessExpiresAt = now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	if err := writeSignIn(path, f); err != nil {
		// The server has rotated the refresh token, so the old one is now
		// spent; without the new pair on disk this machine must sign in
		// again (review 00ef F4).
		return "", fmt.Errorf("the refreshed sign-in could not be saved (%w); run vornikctl companion login again", err)
	}
	return f.AccessToken, nil
}
