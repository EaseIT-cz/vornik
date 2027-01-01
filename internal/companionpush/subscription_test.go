package companionpush

// GitHub #1115 stage 3: the subscription phase (event-subscriptions design,
// amendment 2026-12-16, section F; tests of section I, "Pusher"). Real
// SQLite repositories behind a real HTTP receiver. Found at: design review
// (ab2f B3, B4; 2a5b finding 2); tested at integration, the level a lost or
// reordered event would first show.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

type subEnv struct {
	t      *testing.T
	db     *sql.DB
	keys   *sqlite.APIKeyRepository
	subs   *sqlite.CompanionSubscriptionRepository
	events *sqlite.CompanionEventRepository
	key    *persistence.APIKey
	rx     *subReceiver
	srv    *httptest.Server
	now    time.Time
	counts map[string]int
	mu     sync.Mutex
}

// subReceiver answers fail for the event ids in failIDs (and for every body
// while failAll), 204 otherwise.
type subReceiver struct {
	mu      sync.Mutex
	bodies  []map[string]any
	auth    []string
	failIDs map[float64]bool
	failAll bool
}

func (r *subReceiver) handler(w http.ResponseWriter, req *http.Request) {
	var m map[string]any
	_ = json.NewDecoder(req.Body).Decode(&m)
	r.mu.Lock()
	r.bodies = append(r.bodies, m)
	r.auth = append(r.auth, req.Header.Get("Authorization"))
	fail := r.failAll
	if id, ok := m["event_id"].(float64); ok && r.failIDs[id] {
		fail = true
	}
	r.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (r *subReceiver) delivered() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.bodies...)
}

func newSubEnv(t *testing.T) *subEnv {
	t.Helper()
	db := sqlitetest.Memory(t)
	e := &subEnv{t: t, db: db.DB, keys: sqlite.NewAPIKeyRepository(db.DB), subs: sqlite.NewCompanionSubscriptionRepository(db.DB),
		events: sqlite.NewCompanionEventRepository(db.DB), rx: &subReceiver{failIDs: map[float64]bool{}},
		now: time.Now().UTC(), counts: map[string]int{}}
	e.srv = httptest.NewServer(http.HandlerFunc(e.rx.handler))
	t.Cleanup(e.srv.Close)
	e.key = e.newKey("akey-alpha", "alpha", true)
	return e
}

func (e *subEnv) newKey(id, ns string, admin bool) *persistence.APIKey {
	e.t.Helper()
	k := &persistence.APIKey{ID: id, ProjectID: agentns.ID(ns, "home"), Name: id, KeyHash: "h-" + id,
		KeyPrefix: "sk-vornik-xx", CreatedAt: e.now, ClientKind: "hermes", AgentAdmin: admin}
	if admin {
		k.AgentNamespace = ns
	}
	if err := e.keys.Create(context.Background(), k); err != nil {
		e.t.Fatal(err)
	}
	return k
}

func (e *subEnv) subscribe(key *persistence.APIKey, cursor int64, kinds ...string) {
	e.t.Helper()
	if err := e.subs.Upsert(context.Background(), persistence.CompanionSubscription{APIKeyID: key.ID, URL: e.srv.URL,
		TokenFrom: "secret://" + key.AgentNamespace + "/HOOK", Kinds: kinds, Cursor: cursor, State: "active"}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *subEnv) record(kind, state, subject, project, ns string) int64 {
	e.t.Helper()
	id, _, err := e.events.Record(context.Background(), nil, persistence.CompanionEvent{Kind: kind, State: state,
		SubjectID: subject, ProjectID: project, Namespace: ns})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *subEnv) row(key *persistence.APIKey) *persistence.CompanionSubscription {
	e.t.Helper()
	r, err := e.subs.GetByKey(context.Background(), key.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *subEnv) pusher() *Pusher {
	p := New(Config{
		Outbox:  &fakeOutbox{},
		Allowed: func(string) []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")} },
		Subscriptions: &SubscriptionConfig{
			Subs: e.subs, Events: e.events, Key: e.keys.GetByID,
			Secret: func(name string) (string, bool) {
				if name == "alpha/HOOK" {
					return "hook-secret", true
				}
				return "", false
			},
			OnResult: func(kind, result string) {
				e.mu.Lock()
				e.counts[kind+"/"+result]++
				e.mu.Unlock()
			},
			Now: func() time.Time { return e.now },
		},
		Logger: zerolog.Nop(),
	})
	p.client.reach = func(a netip.Addr, al []netip.Prefix) bool {
		for _, pfx := range al {
			if pfx.Contains(a.Unmap()) {
				return true
			}
		}
		return false
	}
	return p
}

func ids(bodies []map[string]any) []int64 {
	var out []int64
	for _, b := range bodies {
		if v, ok := b["event_id"].(float64); ok {
			out = append(out, int64(v))
		}
	}
	return out
}

func equalIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSubscriptionPass1115_DeliversInOrderWithClosedBody(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "approval", "run")
	home := e.key.ProjectID
	a := e.record("approval", "approved", "apr-1", "", "alpha")
	r := e.record("run", "completed", "task-1", home, "")
	e.pusher().Pass(context.Background())
	got := e.rx.delivered()
	if !equalIDs(ids(got), []int64{a, r}) {
		t.Fatalf("delivered %v, want [%d %d]", ids(got), a, r)
	}
	if len(got[0]) != 4 || got[0]["kind"] != "approval" || got[0]["state"] != "approved" || got[0]["subject_id"] != "apr-1" {
		t.Fatalf("approval body = %v; want event_id, kind, state, subject_id and no project_id", got[0])
	}
	if len(got[1]) != 5 || got[1]["project_id"] != home {
		t.Fatalf("run body = %v; want project_id", got[1])
	}
	if e.rx.auth[0] != "Bearer hook-secret" {
		t.Fatalf("Authorization = %q, want the credential resolved at send", e.rx.auth[0])
	}
	if row := e.row(e.key); row.Cursor != r || row.LastDeliveredAt == nil || row.FailingSince != nil {
		t.Fatalf("row = %+v", row)
	}
	if e.counts["run/delivered"] != 1 || e.counts["approval/delivered"] != 1 {
		t.Fatalf("counts = %v", e.counts)
	}
}

// A failure stops the subscription's pass and keeps order; failing_since is
// set, then cleared by the next delivery; the stored cursor survives a new
// pusher (a restart).
func TestSubscriptionPass1115_FailureKeepsOrderAndRestartResumes(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "run")
	home := e.key.ProjectID
	r1 := e.record("run", "completed", "t1", home, "")
	r2 := e.record("run", "failed", "t2", home, "")
	r3 := e.record("run", "completed", "t3", home, "")
	e.rx.failIDs[float64(r2)] = true
	e.pusher().Pass(context.Background())
	if got := ids(e.rx.delivered()); !equalIDs(got, []int64{r1, r2, r2}) {
		t.Fatalf("posted %v, want r1 then r2 twice (two attempts) and never r3", got)
	}
	row := e.row(e.key)
	if row.Cursor != r1 || row.FailingSince == nil || row.State != "active" {
		t.Fatalf("after the failure: %+v", row)
	}
	if e.counts["run/failed"] != 1 {
		t.Fatalf("counts = %v", e.counts)
	}
	e.rx.mu.Lock()
	e.rx.failIDs = map[float64]bool{}
	e.rx.bodies = nil
	e.rx.mu.Unlock()
	e.pusher().Pass(context.Background()) // a new pusher: what a restart builds
	if got := ids(e.rx.delivered()); !equalIDs(got, []int64{r2, r3}) {
		t.Fatalf("after restart posted %v, want [%d %d]", got, r2, r3)
	}
	if row = e.row(e.key); row.Cursor != r3 || row.FailingSince != nil {
		t.Fatalf("after recovery: %+v", row)
	}
}

func TestSubscriptionPass1115_DisabledAfterSevenDaysFailing(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "run")
	e.record("run", "completed", "t1", e.key.ProjectID, "")
	e.rx.failAll = true
	recent := e.now.Add(-6 * 24 * time.Hour)
	if err := e.subs.MarkFailing(context.Background(), e.key.ID, recent); err != nil {
		t.Fatal(err)
	}
	e.pusher().Pass(context.Background())
	if row := e.row(e.key); row.State != "active" {
		t.Fatalf("disabled after 6 days: %+v", row)
	}
	e.now = e.now.Add(25 * time.Hour)
	e.pusher().Pass(context.Background())
	row := e.row(e.key)
	if row.State != "disabled" || row.FailingSince == nil || !row.FailingSince.Equal(recent.Truncate(time.Millisecond)) && !row.FailingSince.Equal(recent) {
		t.Fatalf("after 7 days 1 hour failing: %+v", row)
	}
	n := len(e.rx.delivered())
	e.pusher().Pass(context.Background())
	if len(e.rx.delivered()) != n {
		t.Fatal("a disabled subscription was posted to")
	}
}

func setFloor(t *testing.T, db *sql.DB, floor int64) {
	t.Helper()
	if _, err := db.Exec(`DELETE FROM companion_events WHERE id <= ?`, floor); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO companion_events_floor (id, retention_floor) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET retention_floor = excluded.retention_floor`, floor); err != nil {
		t.Fatal(err)
	}
}

// A cursor below retention_floor gets one gap body naming the lost window,
// then resumes after the floor (design section B).
func TestSubscriptionPass1115_GapWhenBehindRetention(t *testing.T) {
	e := newSubEnv(t)
	home := e.key.ProjectID
	first := e.record("run", "completed", "t1", home, "")
	e.subscribe(e.key, first, "run")
	lost := e.record("run", "completed", "t2", home, "")
	e.record("run", "completed", "t3", home, "")
	floor := e.record("run", "completed", "t4", home, "")
	after := e.record("run", "failed", "t5", home, "")
	setFloor(t, e.db, floor)
	e.pusher().Pass(context.Background())
	got := e.rx.delivered()
	if len(got) != 2 || got[0]["kind"] != "gap" || got[0]["state"] != "events_lost" ||
		got[0]["from_event_id"] != float64(lost) || got[0]["to_event_id"] != float64(floor) || got[1]["event_id"] != float64(after) {
		t.Fatalf("posted %v; want the gap [%d, %d] then %d", got, lost, floor, after)
	}
	if e.counts["none/gap"] != 1 || e.row(e.key).Cursor != after {
		t.Fatalf("counts %v row %+v", e.counts, e.row(e.key))
	}
	e.pusher().Pass(context.Background())
	if len(e.rx.delivered()) != 2 {
		t.Fatal("the gap was sent again")
	}
}

// A stalled cursor at or above the floor loses nothing and gets no gap.
func TestSubscriptionPass1115_NoGapForAStalledCursorAtTheFloor(t *testing.T) {
	e := newSubEnv(t)
	home := e.key.ProjectID
	e.record("run", "completed", "t1", home, "")
	at := e.record("run", "completed", "t2", home, "")
	next := e.record("run", "completed", "t3", home, "")
	setFloor(t, e.db, at)
	e.subscribe(e.key, at, "run")
	e.pusher().Pass(context.Background())
	got := e.rx.delivered()
	if len(got) != 1 || got[0]["event_id"] != float64(next) {
		t.Fatalf("posted %v, want only %d and no gap", got, next)
	}
}

// Events the key may not see (another project, another namespace, a kind
// not subscribed) are never sent, and still advance the cursor.
func TestSubscriptionPass1115_InvisibleEventsAdvanceButAreNotSent(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "run", "approval")
	e.record("run", "completed", "tb", agentns.ID("beta", "home"), "")
	e.record("approval", "approved", "apr-b", "", "beta")
	e.record("inbox", "run_failed", "t-own", e.key.ProjectID, "")
	last := e.record("run", "completed", "t-other-op", "dev-project", "")
	e.pusher().Pass(context.Background())
	if got := e.rx.delivered(); len(got) != 0 {
		t.Fatalf("posted %v, want nothing", got)
	}
	if row := e.row(e.key); row.Cursor != last {
		t.Fatalf("cursor = %d, want %d", row.Cursor, last)
	}
}

// A key that no longer authenticates, or is not an agent admin key,
// receives nothing.
func TestSubscriptionPass1115_SkipsKeysThatCannotReceive(t *testing.T) {
	e := newSubEnv(t)
	ctx := context.Background()
	past := e.now.Add(-time.Minute)
	expired := &persistence.APIKey{ID: "akey-exp", ProjectID: agentns.ID("gamma", "home"), Name: "akey-exp", KeyHash: "h-exp",
		KeyPrefix: "sk-vornik-xx", CreatedAt: e.now.Add(-time.Hour), ExpiresAt: &past, ClientKind: "hermes",
		AgentAdmin: true, AgentNamespace: "gamma"}
	if err := e.keys.Create(ctx, expired); err != nil {
		t.Fatal(err)
	}
	revoked := e.newKey("akey-rev", "delta", true)
	ordinary := e.newKey("akey-ord", "epsilon", false)
	live := e.newKey("akey-live", "zeta", true)
	// Revoke deletes the row; one is written back, as a row the pusher could
	// meet if a future path revoked without the delete.
	if err := e.keys.Revoke(ctx, revoked.ID); err != nil {
		t.Fatal(err)
	}
	for _, k := range []*persistence.APIKey{expired, revoked, ordinary, live} {
		e.subscribe(k, 0, "run", "approval")
		e.record("run", "completed", "t-"+k.ID, k.ProjectID, "")
	}
	e.pusher().Pass(ctx)
	got := e.rx.delivered()
	if len(got) != 1 || got[0]["subject_id"] != "t-akey-live" {
		t.Fatalf("posted %v; want only the live agent admin key's run", got)
	}
}

func TestMetrics1115_SubscriptionCounter(t *testing.T) {
	m := NewMetrics()
	m.RecordSubscription("run", "delivered") // unattached: no-op
	var nilM *Metrics
	nilM.RecordSubscription("run", "delivered")
	reg := prometheus.NewRegistry()
	m.Attach(reg)
	m.RecordSubscription("none", "gap")
	if got := testutil.ToFloat64(m.subs.WithLabelValues("none", "gap")); got != 1 {
		t.Fatalf("none/gap = %v", got)
	}
}

// GitHub #1115 (design section F: a write that records an event reaches its
// subscriber promptly). The event writers are many and live in the driver
// packages, so the pusher polls the newest event id instead of relying on a
// kick: an event is delivered within the poll, long before the 30 s pass.
func TestSubscriptionPoll1115_NewEventDeliveredWithoutAKick(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "run")
	p := e.pusher()
	p.cfg.Interval = time.Hour // no interval pass during the test
	p.cfg.Subscriptions.Poll = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)
	time.Sleep(50 * time.Millisecond) // the start pass has run, with nothing due
	id := e.record("run", "completed", "task-poll", e.key.ProjectID, "")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := ids(e.rx.delivered()); len(got) == 1 && got[0] == id {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("event %d not delivered within 2 s without a kick; delivered %v", id, ids(e.rx.delivered()))
}

// failingCursor fails every cursor write, as a store outage would.
type failingCursor struct {
	persistence.CompanionSubscriptionRepository
}

func (failingCursor) AdvanceCursor(context.Context, string, int64, int64, time.Time) (bool, error) {
	return false, errors.New("database is locked")
}

// GitHub #1150 C2a-F5 (found at review, the 2026.12.4 audit): a cursor write
// that fails after a 2xx was not counted anywhere, so a store outage was
// visible only as a warning. It is now counted as store_failed, apart from a
// lost compare-and-set, and the event is re-sent next pass.
func TestSubscriptionPass1150_StoreFailureIsCounted(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "run")
	e.record("run", "completed", "task-1", e.key.ProjectID, "")
	p := e.pusher()
	p.cfg.Subscriptions.Subs = failingCursor{e.subs}
	p.Pass(context.Background())
	if e.counts["run/store_failed"] != 1 {
		t.Fatalf("counts = %v, want run/store_failed 1", e.counts)
	}
	if row := e.row(e.key); row.Cursor != 0 {
		t.Fatalf("the cursor must not move: %d", row.Cursor)
	}
}

// GitHub #1175 C3-F6 (found at review, the 2026.12.5 audit): a failed cursor
// write past events the key may not see was counted under "none", the gap's
// kind, so it read as a failed gap.
func TestSubscriptionPass1175_SkipAheadStoreFailureHasItsOwnKind(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "approval") // a run event is not visible to it
	e.record("run", "completed", "task-1", e.key.ProjectID, "")
	p := e.pusher()
	p.cfg.Subscriptions.Subs = failingCursor{e.subs}
	p.Pass(context.Background())
	if e.counts["skipped/store_failed"] != 1 || e.counts["none/store_failed"] != 0 {
		t.Fatalf("counts = %v, want skipped/store_failed 1 and no none/store_failed", e.counts)
	}
	if got := len(e.rx.delivered()); got != 0 {
		t.Fatalf("%d bodies sent, want none", got)
	}
}

// GitHub #1539: every node of a cluster polls the events, and each sent them.
func TestSubscriptionPass1539_OnlyTheLeaderSends(t *testing.T) {
	e := newSubEnv(t)
	e.subscribe(e.key, 0, "approval")
	id := e.record("approval", "approved", "apr-1", "", "alpha")
	leads := false
	p := e.pusher()
	p.cfg.Subscriptions.Leader = func() bool { return leads }
	p.Pass(context.Background())
	if got := e.rx.delivered(); len(got) != 0 {
		t.Fatalf("a node that does not lead sent %v", got)
	}
	leads = true
	p.Pass(context.Background())
	if got := ids(e.rx.delivered()); !equalIDs(got, []int64{id}) {
		t.Fatalf("the leader sent %v, want [%d]", got, id)
	}
}
