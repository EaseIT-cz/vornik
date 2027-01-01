package forge

// GitHub #244 (github-app-channel design, "Inline review comments and
// installation pacing"): one gate per credential, shared by every provider
// built for it. A rate-limited answer holds every call until the wait the
// forge asked for; content-creating calls are spaced a second apart. Moved
// here from forge/github for GitHub #1133 so GitLab paces the same way
// (forge-provider-design.md §10.2).

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	forgeRateHeld = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "vornik", Name: "forge_rate_held_total",
		Help: "Forge rate holds set (retry_after, reset, default) and calls refused because of a hold (refused), per daemon (GitHub #244).",
	}, []string{"reason"})
	forgePacedSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "vornik", Name: "forge_paced_seconds",
		Help:    "Seconds a forge write waited for its credential's spacing (GitHub #244).",
		Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 30},
	})
)

// maxPaceWait bounds a write's wait: a longer one fails instead of holding
// a step.
const maxPaceWait = 30 * time.Second

// writeSpacing follows GitHub's guidance for its secondary limits, and is
// applied to GitLab as well. A variable only so tests, which share the
// process-wide gates, can run without waiting (SetWriteSpacing).
var writeSpacing = time.Second

// SetWriteSpacing sets the write spacing and returns the previous value.
// For tests only.
func SetWriteSpacing(d time.Duration) time.Duration {
	prev := writeSpacing
	writeSpacing = d
	return prev
}

// Gate paces one credential's calls.
type Gate struct {
	mu        sync.Mutex
	holdUntil time.Time
	nextWrite time.Time
}

var (
	gatesMu sync.Mutex
	gates   = map[string]*Gate{}
)

// GateFor returns the process-wide gate for key (an API base and the
// credential's identity).
func GateFor(key string) *Gate {
	gatesMu.Lock()
	defer gatesMu.Unlock()
	g := gates[key]
	if g == nil {
		g = &Gate{}
		gates[key] = g
	}
	return g
}

func errHeld(until time.Time) error {
	return &rateLimitError{until: until,
		error: errors.New("forge: the credential is rate-limited until " + until.UTC().Format(time.RFC3339) + "; not sent")}
}

func (g *Gate) admit(write bool, now time.Time) (time.Duration, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.holdUntil) {
		return 0, errHeld(g.holdUntil)
	}
	if !write {
		return 0, nil
	}
	at := now
	if g.nextWrite.After(at) {
		at = g.nextWrite
	}
	wait := at.Sub(now)
	if wait > maxPaceWait {
		return 0, fmt.Errorf("forge: %s of writes queued for this credential; not sent", wait.Round(time.Second))
	}
	g.nextWrite = at.Add(writeSpacing)
	return wait, nil
}

func (g *Gate) held(now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.holdUntil) {
		return errHeld(g.holdUntil)
	}
	return nil
}

func (g *Gate) hold(now time.Time, d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if until := now.Add(d); until.After(g.holdUntil) {
		g.holdUntil = until
	}
}

// DoPaced sends req through gate and reads the answer through a cap of
// maxBytes. A response longer than the cap is an error, never a partial
// body (#838), and a rate-limited answer holds the gate for the wait the
// forge asked for. who prefixes errors ("forge/github").
func DoPaced(client *http.Client, gate *Gate, req *http.Request, who string, maxBytes int) (*http.Response, []byte, error) {
	write := req.Method != http.MethodGet && req.Method != http.MethodHead
	wait, err := gate.admit(write, time.Now())
	if err != nil {
		forgeRateHeld.WithLabelValues("refused").Inc()
		return nil, nil, err
	}
	if wait > 0 {
		forgePacedSeconds.Observe(wait.Seconds())
		t := time.NewTimer(wait)
		select {
		case <-req.Context().Done():
			t.Stop()
			return nil, nil, req.Context().Err()
		case <-t.C:
		}
		// A hold set by another call during the wait still stops this one.
		if err := gate.held(time.Now()); err != nil {
			forgeRateHeld.WithLabelValues("refused").Inc()
			return nil, nil, err
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %s %s: %w", who, req.Method, req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: read %s %s response: %w", who, req.Method, req.URL.Path, err)
	}
	if len(body) > maxBytes {
		return nil, nil, fmt.Errorf("%s: %s %s response exceeds the %d-byte size cap; not reviewed rather than reviewed in part",
			who, req.Method, req.URL.Path, maxBytes)
	}
	if IsRateLimited(resp.StatusCode, resp.Header) {
		now := time.Now()
		if d, why := RetryAfter(resp.Header, now); d > 0 {
			gate.hold(now, d)
			forgeRateHeld.WithLabelValues(why).Inc()
		}
	}
	return resp, body, nil
}
