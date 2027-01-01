package approverdevice

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

// GitHub #1706: a page on a sibling subdomain, or on another port of the same
// host, could change what a paired phone approves and where its notices go.
// SameSite=Strict sends the device cookie with such a request, and the ladder
// accepted Sec-Fetch-Site: same-site.
func TestDevicePages1706_ASiblingPageChangesNothing(t *testing.T) {
	f := newFixture(t)
	srv := serve(t, f)
	phone := newBrowser(t, srv)
	code, _, _ := f.svc.StartPairing(context.Background(), "Pixel")
	phone.pairWith(code)
	d, err := f.svc.Authenticate(context.Background(), phone.deviceCookie())
	if err != nil {
		t.Fatal(err)
	}

	// Every POST the surface has, from the route table, and the pairing form.
	posts := 0
	for _, rt := range Routes() {
		if rt.Method != http.MethodPost {
			continue
		}
		posts++
		for name, hdr := range map[string]map[string]string{
			"sibling subdomain":                       {"Sec-Fetch-Site": "same-site", "Origin": "https://blog.example.com"},
			"same-site, no Origin":                    {"Sec-Fetch-Site": "same-site", "Origin": ""},
			"another port, browser without Sec-Fetch": {"Origin": "http://127.0.0.1:1"},
		} {
			res, body := phone.do(http.MethodPost, rt.Path, url.Values{"endpoint": {"https://fcm.googleapis.com/x"}}, hdr)
			if res.StatusCode != http.StatusForbidden {
				t.Errorf("%s from %s: %d, want 403: %.80s", rt.Path, name, res.StatusCode, body)
			}
		}
	}
	if posts < 15 {
		t.Fatalf("only %d POST routes examined", posts)
	}

	// The phone's own page still works, with Sec-Fetch-Site and, as over plain
	// http on a LAN address, with Origin alone.
	for name, hdr := range map[string]map[string]string{
		"with Sec-Fetch-Site": {"Sec-Fetch-Site": "same-origin"},
		"with Origin alone":   nil,
	} {
		if res, _ := phone.do(http.MethodPost, "/ui/approve/devices/dev_unknown/revoke", url.Values{}, hdr); res.StatusCode == http.StatusForbidden {
			t.Errorf("own page %s: refused", name)
		}
	}
	res, _ := phone.do(http.MethodPost, "/ui/approve/devices/"+d.ID+"/revoke", url.Values{}, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if res.StatusCode != http.StatusOK || phone.deviceCookie() != "" {
		t.Errorf("own page's revoke: %d", res.StatusCode)
	}
}
