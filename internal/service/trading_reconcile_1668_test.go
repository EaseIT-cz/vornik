package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1668: the reconcile at the daemon's start rewrites the ledger of
// orders and was tested only through a replaced function. Here it runs on a
// real store against a broker that speaks HTTP.

// staleOrders holds one order for each thing the broker can say about it.
func staleOrders(t *testing.T, broker http.HandlerFunc) (*Container, func() map[string]persistence.TradingOrder) {
	t.Helper()
	ctx := context.Background()
	db := sqlitetest.File(t, "orders.db")
	repo := sqlite.NewTradingOrderRepository(db.DB)
	old, fresh := time.Now().UTC().Add(-48*time.Hour), time.Now().UTC().Add(-time.Hour)
	for id, o := range map[string]struct {
		status string
		at     time.Time
	}{
		"o-filled": {"submitted", old}, "o-cancelled": {"submitted", old}, "o-rejected": {"submitted", old},
		"o-open": {"submitted", old}, "o-unknown": {"submitted", old},
		"o-fresh": {"submitted", fresh}, "o-settled": {"filled", old},
	} {
		require.NoError(t, repo.Record(ctx, &persistence.TradingOrder{ID: id, ProjectID: "p", IdempotencyKey: "k-" + id, Mode: "paper",
			Symbol: "SPY", Action: "BUY", OrderType: "MKT", Qty: 1, TimeInForce: "DAY", Status: o.status, SubmittedAt: o.at}))
	}
	srv := httptest.NewServer(broker)
	t.Cleanup(srv.Close)
	t.Setenv("VORNIK_BROKER_BASE_URL", srv.URL)
	c := &Container{Logger: zerolog.Nop(), DB: db.DB, repos: &storage.Repositories{TradingOrders: repo}}
	return c, func() map[string]persistence.TradingOrder {
		rows, err := repo.List(ctx, persistence.TradingOrderFilter{PageSize: 100})
		require.NoError(t, err)
		out := map[string]persistence.TradingOrder{}
		for _, r := range rows {
			out[r.ID] = *r
		}
		require.Len(t, out, 7)
		return out
	}
}

func toolAnswer(t *testing.T, text string, isError bool) http.HandlerFunc {
	t.Helper()
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1,
		"result": map[string]any{"isError": isError, "content": []map[string]any{{"type": "text", "text": text}}}})
	require.NoError(t, err)
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(b) }
}

func TestReconcileStaleTradingOrders_TakesTheBrokersWord_1668(t *testing.T) {
	answer := toolAnswer(t, `{"open":[{"client_tag":"o-open","status":"submitted"}],
		"recent":[{"client_tag":"o-filled","status":"filled"},{"client_tag":"o-cancelled","status":"cancelled"},
		{"client_tag":"o-rejected","status":"rejected"},{"client_tag":"o-fresh","status":"cancelled"}]}`, false)
	var asked []string
	c, orders := staleOrders(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Method string
			Params struct{ Name string }
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		asked = append(asked, r.Method+" "+r.URL.Path+" "+body.Method+" "+body.Params.Name)
		answer(w, r)
	})
	c.reconcileStaleTradingOrders(context.Background())
	require.Equal(t, []string{"POST /message tools/call get_orders"}, asked)

	got := orders()
	for id, want := range map[string]string{"o-filled": "filled", "o-cancelled": "cancelled", "o-rejected": "rejected", "o-unknown": "orphaned"} {
		require.Equal(t, want, got[id].Status, id)
		require.Contains(t, got[id].LastStatusReason, "boot_reconcile", id)
		require.NotNil(t, got[id].TerminalAt, id)
	}
	// Still open at the broker, or too young to be judged.
	for _, id := range []string{"o-open", "o-fresh"} {
		require.Equal(t, "submitted", got[id].Status, id)
		require.Nil(t, got[id].TerminalAt, id)
	}
	require.Empty(t, got["o-settled"].LastStatusReason)
}

// A broker that gives no list of orders says nothing about any order. Reading
// that as an empty list would write off every open order as orphaned.
func TestReconcileStaleTradingOrders_NoAnswerChangesNothing_1668(t *testing.T) {
	raw := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
	}
	for name, broker := range map[string]http.HandlerFunc{
		"hangs up":                      func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"HTTP 500":                      func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"no JSON":                       raw("<html>"),
		"an error of the protocol":      raw(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"unknown tool"}}`),
		"an error of the tool":          toolAnswer(t, "sidecar: connection refused", true),
		"an error of the tool, as JSON": toolAnswer(t, `{"error":"not connected to IBKR"}`, true),
	} {
		t.Run(name, func(t *testing.T) {
			c, orders := staleOrders(t, broker)
			before := orders()
			c.reconcileStaleTradingOrders(context.Background())
			require.Equal(t, before, orders())
		})
	}
}

func TestReconcileStaleTradingOrders_WithoutADatabase_1668(*testing.T) {
	(&Container{Logger: zerolog.Nop()}).reconcileStaleTradingOrders(context.Background())
}
