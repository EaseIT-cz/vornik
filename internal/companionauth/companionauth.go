// Package companionauth keeps a machine's companion OAuth sign-in in its key
// file (LLD 25 F4.1 A, GitHub #1024): vornikctl companion login runs the
// device grant (RFC 8628) and writes the tokens; Token returns a current
// access token, refreshing under a lock so two programs on one machine never
// present the same refresh token (the server would read that as reuse and
// end the sign-in).
//
// A key file holds either a companion key (plain text, as before) or, after
// a sign-in, a JSON object (File). Both live at the path the bridge reads,
// mode 0600.
package companionauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// DeviceGrantType is the RFC 8628 grant type.
const DeviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"

// reuseWindow: an access token with more time left than this is reused.
const reuseWindow = 60 * time.Second

// File is the key file's content after a sign-in.
type File struct {
	Kind            string    `json:"kind"` // "oauth"
	URL             string    `json:"url"`  // Vornik's base URL
	ClientID        string    `json:"client_id"`
	AccessToken     string    `json:"access_token"`
	AccessExpiresAt time.Time `json:"access_expires_at"`
	RefreshToken    string    `json:"refresh_token"`
}

// IsOAuth reports whether key-file content is a sign-in rather than a key.
func IsOAuth(content string) bool {
	return strings.HasPrefix(strings.TrimSpace(content), "{")
}

// Parse reads a sign-in from key-file content.
func Parse(content string) (*File, error) {
	var f File
	if err := json.Unmarshal([]byte(content), &f); err != nil {
		return nil, fmt.Errorf("the key file is not a valid sign-in: %w", err)
	}
	if f.Kind != "oauth" || f.URL == "" || f.ClientID == "" || f.RefreshToken == "" {
		return nil, errors.New("the key file's sign-in is incomplete; run vornikctl companion login again")
	}
	return &f, nil
}

// tokenResponse is the token endpoint's answer (success or RFC 6749 error).
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

// postForm posts a form and decodes the JSON answer, bounded in size.
func postForm(ctx context.Context, hc *http.Client, endpoint string, v url.Values, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(v.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return resp.StatusCode, err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.StatusCode, fmt.Errorf("%s answered %d with a body that is not JSON", endpoint, resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// writeSignIn stores f at path the crash-safe way (F4.1 A): first to
// <path>.next (0600), then renamed over path. A crash between the server's
// answer and the rename leaves .next, which the next locked caller renames
// into place before anything else.
func writeSignIn(path string, f *File) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	next := path + ".next"
	// A fresh file, created 0600 exclusively: a stale .next (or a symlink
	// planted there) is removed first, so the tokens are never written into
	// a file another mode or owner already holds (review 00ef F5).
	if err := os.Remove(next); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", next, err)
	}
	fh, err := os.OpenFile(next, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", next, err)
	}
	if _, err := fh.Write(append(b, '\n')); err != nil {
		_ = fh.Close()
		return fmt.Errorf("write %s: %w", next, err)
	}
	if err := fh.Close(); err != nil {
		return fmt.Errorf("write %s: %w", next, err)
	}
	return os.Rename(next, path)
}

// recoverNext renames a leftover <path>.next into place (a crash after the
// server rotated the refresh token and before the rename). Only a regular
// file, mode 0600, holding a sign-in to the same Vornik and client as the
// key file is recovered; anything else is removed (review 00ef F2).
func recoverNext(path string) error {
	next := path + ".next"
	fi, err := os.Lstat(next)
	if err != nil {
		return nil
	}
	b, rerr := os.ReadFile(next)
	nf, perr := Parse(string(b))
	ok := fi.Mode().IsRegular() && fi.Mode().Perm() == 0o600 && rerr == nil && perr == nil
	// nf is read only once Parse succeeded (CE code scanning #218/#219).
	if ok && nf != nil {
		if cur, err := os.ReadFile(path); err == nil && IsOAuth(string(cur)) {
			if cf, err := Parse(string(cur)); err == nil && (cf.URL != nf.URL || cf.ClientID != nf.ClientID) {
				ok = false
			}
		}
	}
	if !ok {
		return os.Remove(next)
	}
	return os.Rename(next, path)
}
