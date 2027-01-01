//go:build e2e_http || e2e_ui

package testbed

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// Gate stands between the daemon and an HTTP service. It counts the requests
// that arrive, and can hold one of them: the held request has reached the
// other side and gets no answer, which fixes the moment at which a test kills
// the daemon. No test has to sleep for it.
type Gate struct {
	mu     sync.Mutex
	bodies []string
	match  string
	held   chan struct{}
	open   chan struct{}
	server *httptest.Server
	target *url.URL
	fault  func(w http.ResponseWriter, body string) bool
}

// NewGate starts one for a test, in front of nothing yet.
func NewGate(t testing.TB) *Gate {
	t.Helper()
	g := &Gate{open: make(chan struct{})}
	g.server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(func() {
		g.Open()
		g.server.CloseClientConnections()
		g.server.Close()
	})
	return g
}

// Front puts the gate before the service at target and returns the address
// to use instead of it.
func (g *Gate) Front(target string) string {
	u, err := url.Parse(target)
	if err != nil {
		panic(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.target = &url.URL{Scheme: u.Scheme, Host: u.Host}
	return g.server.URL + u.Path
}

// FrontHandler is Front for a stand-in of the test's own.
func (g *Gate) FrontHandler(t testing.TB, h http.Handler) string {
	t.Helper()
	service := httptest.NewServer(h)
	t.Cleanup(service.Close)
	return g.Front(service.URL)
}

// BeforeTheModel is an edit of a daemon's configuration (Options.Config):
// each request to the model passes the gate.
func (g *Gate) BeforeTheModel(config string) string {
	head, rest, _ := strings.Cut(config, "\nchat:\n")
	before, rest, ok := strings.Cut(rest, "  endpoint: \"")
	model, rest, ok2 := strings.Cut(rest, "\"")
	if !ok || !ok2 {
		panic("testbed: the configuration names no model")
	}
	return head + "\nchat:\n" + before + "  endpoint: \"" + g.Front(model) + "\"" + rest
}

// Hold holds the next request whose body contains part, and those like it
// after it, until Open. The channel closes when the first has arrived.
func (g *Gate) Hold(part string) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.match, g.held, g.open = part, make(chan struct{}), make(chan struct{})
	return g.held
}

// Open answers what is held and holds nothing more.
func (g *Gate) Open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.match != "" {
		g.match = ""
		close(g.open)
	}
}

// Disturb lets the service misbehave: fault sees each request first and says
// whether it has answered it itself. Such a request does not reach the service.
// To break the connection it panics with http.ErrAbortHandler. nil ends it.
func (g *Gate) Disturb(fault func(w http.ResponseWriter, body string) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fault = fault
}

// Count is how many requests with part in their body have arrived.
func (g *Gate) Count(part string) (n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, b := range g.bodies {
		if strings.Contains(b, part) {
			n++
		}
	}
	return n
}

func (g *Gate) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	g.mu.Lock()
	g.bodies = append(g.bodies, string(body))
	target, fault, wait := g.target, g.fault, (chan struct{})(nil)
	if g.match != "" && strings.Contains(string(body), g.match) {
		wait = g.open
		if g.held != nil {
			close(g.held)
			g.held = nil
		}
	}
	g.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-r.Context().Done(): // the daemon is gone
			return
		}
	}
	if fault != nil && fault(w, string(body)) {
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	(&httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(p *httputil.ProxyRequest) { p.SetURL(target) }}).ServeHTTP(w, r)
}
