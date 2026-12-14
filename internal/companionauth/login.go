package companionauth

import (
	"bytes"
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

// LoginOptions configure one sign-in.
type LoginOptions struct {
	URL        string // Vornik's base URL
	Path       string // the key file
	ClientName string // how the client names itself, shown at consent
	Force      bool   // replace a companion key held in the file
	Load       Loader
	HTTP       *http.Client
	Out        io.Writer // where the code and the page address are printed
	Now        func() time.Time
	Sleep      func(context.Context, time.Duration) error
}

// Login runs the device grant (RFC 8628) and stores the tokens in the key
// file (F4.1 A). It refuses a file that holds a companion key unless Force,
// and replaces an existing sign-in only after the new one succeeds, so a
// failed sign-in leaves the old tokens in place.
func Login(ctx context.Context, o LoginOptions) error {
	base := strings.TrimRight(o.URL, "/")
	clientID := ""
	if content, err := o.Load(o.Path); err == nil {
		if !IsOAuth(content) && !o.Force {
			return fmt.Errorf("%s holds a companion key, which automation may depend on; pass --force to replace it with a sign-in", o.Path)
		}
		if f, perr := Parse(content); perr == nil && f.URL == base {
			clientID = f.ClientID // the same Vornik: keep the registration
		}
	} else if _, statErr := os.Lstat(o.Path); statErr == nil {
		return err // the file exists but fails the ownership or mode checks
	}
	if clientID == "" {
		id, err := registerDeviceClient(ctx, o.HTTP, base, o.ClientName)
		if err != nil {
			return err
		}
		clientID = id
	}
	var da struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
		Description     string `json:"error_description"`
	}
	status, err := postForm(ctx, o.HTTP, base+"/oauth/device_authorization", url.Values{"client_id": {clientID}}, &da)
	if err != nil {
		return fmt.Errorf("start the sign-in: %w", err)
	}
	if status != http.StatusOK || da.DeviceCode == "" {
		return fmt.Errorf("vornik refused to start the sign-in (%s: %s); is companion.oauth enabled there?", da.Error, da.Description)
	}
	_, _ = fmt.Fprintf(o.Out, "Open %s in any browser and enter the code %s\nWaiting for the approval (the code expires in %d minutes)...\n",
		da.VerificationURI, da.UserCode, da.ExpiresIn/60)
	tr, err := pollDevice(ctx, o, base, clientID, da.DeviceCode, da.Interval, da.ExpiresIn)
	if err != nil {
		return err
	}
	unlock, err := lockFile(o.Path)
	if err != nil {
		return err
	}
	defer unlock()
	if err := writeSignIn(o.Path, &File{Kind: "oauth", URL: base, ClientID: clientID, AccessToken: tr.AccessToken,
		AccessExpiresAt: o.Now().Add(time.Duration(tr.ExpiresIn) * time.Second), RefreshToken: tr.RefreshToken}); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(o.Out, "Signed in. %s now holds this machine's sign-in.\n", o.Path)
	return nil
}

// pollDevice polls the token endpoint until the person approves, declines
// or the code expires, honouring the interval and slow_down (RFC 8628 §3.5).
func pollDevice(ctx context.Context, o LoginOptions, base, clientID, deviceCode string, intervalSec, expiresIn int) (*tokenResponse, error) {
	expired := errors.New("the code expired before it was approved; run vornikctl companion login again")
	interval := time.Duration(intervalSec) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	deadline := o.Now().Add(time.Duration(expiresIn) * time.Second)
	for {
		if err := o.Sleep(ctx, interval); err != nil {
			return nil, err
		}
		var tr tokenResponse
		status, err := postForm(ctx, o.HTTP, base+"/oauth/token", url.Values{"grant_type": {DeviceGrantType},
			"device_code": {deviceCode}, "client_id": {clientID}}, &tr)
		if err != nil {
			return nil, fmt.Errorf("poll for the approval: %w", err)
		}
		switch {
		case status == http.StatusOK && tr.AccessToken != "" && tr.RefreshToken != "":
			return &tr, nil
		case tr.Error == "authorization_pending":
		case tr.Error == "slow_down":
			interval += 5 * time.Second
		case tr.Error == "access_denied":
			return nil, errors.New("the sign-in was declined in the browser")
		case tr.Error == "expired_token":
			return nil, expired
		default:
			return nil, fmt.Errorf("the sign-in failed (%s: %s)", tr.Error, tr.Description)
		}
		if o.Now().After(deadline) {
			return nil, expired
		}
	}
}

// registerDeviceClient registers this machine as a device client: no
// redirect URIs, grant_types exactly the device grant and refresh_token.
func registerDeviceClient(ctx context.Context, hc *http.Client, base, name string) (string, error) {
	body, _ := json.Marshal(map[string]any{"client_name": name, "grant_types": []string{DeviceGrantType, "refresh_token"}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/oauth/register", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("register this machine with Vornik: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		ClientID string `json:"client_id"`
		Error    string `json:"error"`
		Desc     string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil || resp.StatusCode != http.StatusCreated || out.ClientID == "" {
		return "", fmt.Errorf("vornik refused to register this machine (%d %s: %s); is companion.oauth enabled there?", resp.StatusCode, out.Error, out.Desc)
	}
	return out.ClientID, nil
}
