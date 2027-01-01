package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/ratelimit"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #1227 (LLD 25, Amendment 2026-12-21; found at production: a key
// saved only in the plugin options never reached /rag-ingest). A companion
// key mints a one-use call ticket with call_ticket; the ticket stands for
// that key for one tools/call of one tool, through the real auth chain and
// the real handler.

type memTickets1227 struct {
	mu   sync.Mutex
	rows map[string]*persistence.CompanionCallTicket
	// countErr, when set, is what counting answers.
	countErr error
}

func (m *memTickets1227) CreateCallTicket(_ context.Context, t persistence.CompanionCallTicket) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]*persistence.CompanionCallTicket{}
	}
	m.rows[t.TicketHash] = &t
	return nil
}

func (m *memTickets1227) ConsumeCallTicket(_ context.Context, h string, now time.Time) (*persistence.CompanionCallTicket, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.rows[h]
	if !ok || t.UsedAt != nil || !t.ExpiresAt.After(now) {
		return nil, persistence.ErrNotFound
	}
	t.UsedAt = &now
	cp := *t
	return &cp, nil
}

func (m *memTickets1227) CountLiveCallTickets(_ context.Context, keyID string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.countErr != nil {
		return 0, m.countErr
	}
	n := 0
	for _, t := range m.rows {
		if t.KeyID == keyID && t.UsedAt == nil && t.ExpiresAt.After(now) {
			n++
		}
	}
	return n, nil
}

type rig1227 struct {
	h       http.Handler
	tickets *memTickets1227
	keys    *memAPIKeyRepo
	raw     string
	logs    *bytes.Buffer
}

func newRig1227(t *testing.T, mut func(*persistence.APIKey)) *rig1227 {
	t.Helper()
	srv, keyRepo, _ := newCompanionMCPServer(t)
	raw, row := seedCompanionKey(t, keyRepo, "alpha", []string{"wf-alpha"})
	if mut != nil {
		for _, stored := range keyRepo.rows { // the repo keeps its own copy
			if stored.ID == row.ID {
				mut(stored)
			}
		}
	}
	logs := &bytes.Buffer{}
	srv.logger = zerolog.New(logs)
	prev := log.Logger
	log.Logger = zerolog.New(logs)
	t.Cleanup(func() { log.Logger = prev })
	tk := &memTickets1227{}
	srv.companionCallTickets = tk
	det, err := secrets.NewMultiDetector(secrets.Config{}) // knows a ticket by name (#1438); call_ticket must still return it whole
	require.NoError(t, err)
	srv.secretsDetector = det
	cfg := AuthConfig{Enabled: true, APIKeyLookup: keyRepo, APIKeyByID: keyRepo, CompanionCallTickets: tk,
		APIKeyLimiter: ratelimit.NewAPIKeyLimiter()}
	return &rig1227{h: AuthMiddleware(cfg)(http.HandlerFunc(srv.CompanionMCPHandler)), tickets: tk, keys: keyRepo, raw: raw, logs: logs}
}

func (g *rig1227) post(path, bearer string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, req)
	return rec
}

func rpc1227(method string, params any) map[string]any {
	m := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		m["params"] = params
	}
	return m
}

func call1227(tool string, args map[string]any) map[string]any {
	return rpc1227("tools/call", map[string]any{"name": tool, "arguments": args})
}

// mint calls call_ticket with the key and returns the ticket.
func (g *rig1227) mint(t *testing.T) string {
	t.Helper()
	rec := g.post(companionMCPPath, g.raw, call1227("call_ticket", map[string]any{}))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Result mcpToolCallResult `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), rec.Body.String())
	require.False(t, resp.Result.IsError, rec.Body.String())
	var out struct {
		Ticket    string `json:"ticket"`
		ExpiresIn int    `json:"expires_in"`
		Tool      string `json:"tool"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp.Result.Content[0].Text), &out))
	require.True(t, strings.HasPrefix(out.Ticket, "vo_tk_"), out.Ticket)
	require.Equal(t, 300, out.ExpiresIn)
	require.Equal(t, "delegate", out.Tool)
	return out.Ticket
}

func TestCallTicket1227_AKeyMintsADelegateTicket(t *testing.T) {
	g := newRig1227(t, nil)
	tk := g.mint(t)
	require.Len(t, g.tickets.rows, 1)
	for h, row := range g.tickets.rows {
		require.NotContains(t, h, "vo_tk_", "the raw ticket was stored")
		require.Equal(t, "delegate", row.Tool)
		require.Equal(t, "akey-co-alpha", row.KeyID)
		require.WithinDuration(t, time.Now().Add(5*time.Minute), row.ExpiresAt, 5*time.Second)
	}
	require.NotContains(t, g.logs.String(), tk, "the ticket was logged")
	require.NotContains(t, g.logs.String(), "vo_tk_")
}

func TestCallTicket1227_ATicketMakesOneCallOfItsToolAndNothingElse(t *testing.T) {
	g := newRig1227(t, nil)
	// A ticket is confined to its own tool. This test stores a catalog ticket
	// directly, so it can show a ticket reaches its own tool without running
	// a delegate here.
	catalogTicket := func() string {
		raw := "vo_tk_catalog" + strings.Repeat("x", 30)
		require.NoError(t, g.tickets.CreateCallTicket(context.Background(), persistence.CompanionCallTicket{
			TicketHash: hashTicket(raw), KeyID: "akey-co-alpha", Tool: "catalog",
			CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute)}))
		return raw
	}
	tk := catalogTicket()
	rec := g.post(companionMCPPath, tk, call1227("catalog", map[string]any{}))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "wf-alpha", "the ticket did not reach its tool")
	require.NotContains(t, rec.Body.String(), "a call ticket allows")
	require.NotContains(t, rec.Body.String(), "auth:")
	// Spent: the second use is refused at authentication, with the fixed
	// text every bad credential gets, never the refusal's class (review 3606).
	rec = g.post(companionMCPPath, tk, call1227("catalog", map[string]any{}))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Contains(t, rec.Body.String(), "Invalid API key")
	require.NotContains(t, rec.Body.String(), "ticket_not_live")

	for name, body := range map[string]map[string]any{
		"tools/list":         rpc1227("tools/list", nil),
		"initialize":         rpc1227("initialize", map[string]any{}),
		"another tool":       call1227("remember", map[string]any{"content": "x"}),
		"call_ticket itself": call1227("call_ticket", map[string]any{}),
		"a modern request": rpc1227("tools/call", map[string]any{"name": "status", "arguments": map[string]any{"task_id": "t"},
			"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28"}}),
	} {
		t.Run(name, func(t *testing.T) {
			// A delegate ticket: each of these is outside it.
			rec := g.post(companionMCPPath, g.mint(t), body)
			require.Contains(t, rec.Body.String(), "a call ticket allows one delegate call", rec.Body.String())
		})
	}
	// Another path: the middleware's companion path rule refuses it before
	// any handler (review 3606 note 2: the message is the middleware's).
	rec = g.post("/api/v1/projects/alpha/tasks", g.mint(t), map[string]any{})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "companion API keys may only use /api/v1/mcp/companion")
	require.NotContains(t, g.logs.String(), "vo_tk_", "a ticket was logged")
}

func TestCallTicket1227_ATicketCannotMintAndCapsAtTen(t *testing.T) {
	g := newRig1227(t, nil)
	for i := 0; i < maxLiveCallTickets; i++ {
		g.mint(t)
	}
	rec := g.post(companionMCPPath, g.raw, call1227("call_ticket", map[string]any{}))
	require.Contains(t, rec.Body.String(), "10 unused call tickets")
}

func TestCallTicket1227_ARefusedRequestSpendsTheTicket(t *testing.T) {
	one := 1
	g := newRig1227(t, func(k *persistence.APIKey) { k.RateLimitRPS, k.RateLimitBurst = &one, &one })
	tk := g.mint(t) // takes the key's one token
	require.Equal(t, http.StatusTooManyRequests, g.post(companionMCPPath, tk, call1227("delegate", map[string]any{})).Code)
	time.Sleep(1100 * time.Millisecond)
	require.Equal(t, http.StatusUnauthorized, g.post(companionMCPPath, tk, call1227("delegate", map[string]any{})).Code,
		"a ticket spent by a rate-limited request was accepted again")

	g2 := newRig1227(t, nil)
	tk = g2.mint(t)
	big := call1227("delegate", map[string]any{"prompt": strings.Repeat("x", companionMCPMaxBodyBytes+10)})
	require.Equal(t, http.StatusRequestEntityTooLarge, g2.post(companionMCPPath, tk, big).Code)
	require.Equal(t, http.StatusUnauthorized, g2.post(companionMCPPath, tk, call1227("delegate", map[string]any{})).Code)
}

func TestCallTicket1227_AMemoryOnlyKeyGetsNoTicket(t *testing.T) {
	g := newRig1227(t, func(k *persistence.APIKey) { k.DelegateDisabled = true })
	rec := g.post(companionMCPPath, g.raw, call1227("call_ticket", map[string]any{}))
	require.Contains(t, rec.Body.String(), "DELEGATE_DISABLED")
}

// The double keeps the registered miss contract (misscontract.go).
// GitHub #1231 item 7 (found at review): a store error reached the model
// verbatim. It is logged; the model reads fixed text.
func TestCallTicket1231_AStoreErrorIsLoggedNotReturned(t *testing.T) {
	g := newRig1227(t, nil)
	g.tickets.countErr = errors.New("dial tcp db-host-canary:5432: refused")
	body := g.post(companionMCPPath, g.raw, call1227("call_ticket", map[string]any{})).Body.String()
	require.Contains(t, body, "could not make a call ticket")
	require.NotContains(t, body, "db-host-canary")
	require.Contains(t, g.logs.String(), "db-host-canary")
}

func TestMemTickets1227_MissContract(t *testing.T) {
	repotest.AssertMiss(t, "CompanionCallTickets.ConsumeCallTicket", func() (*persistence.CompanionCallTicket, error) {
		return (&memTickets1227{}).ConsumeCallTicket(context.Background(), "absent", time.Now())
	})
}
