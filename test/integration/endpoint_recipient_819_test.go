package integration_test

// GitHub #819, code review 2026-12-24, B1: the usage and chat audit rows must
// name the server that got the prompt. The recipient was looked up from the
// model name in the REPLY. A server that answers "qwen" to "gpu-box/qwen"
// matched no route, so the default, paid provider was recorded as the
// recipient of a prompt it never received, and a local call was priced as a
// paid one. That is wrong in the ledger and in the Art 15 report.
//
// This file has no build tag: `go test ./...` runs it on SQLite, and the
// tagged file beside it runs the same calls on PostgreSQL.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/pricing"
)

const (
	box819  = "http:10.1.2.3" // a private endpoint, so its price is notional
	paid819 = "openrouter:openrouter"
)

func TestEndpointRecipient819_SQLite(t *testing.T) {
	db := sqlitetest.File(t, "recipient.db")
	runEndpointRecipient819(t, db.DB, sqlite.NewTaskLLMUsageRepository(db.DB), sqlite.NewChatAuditRepository(db.DB))
}

// modelServer819 answers every model name with "qwen", as llama.cpp does, or
// fails every call.
func modelServer819(t *testing.T, fail bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		const usage = `"usage":{"prompt_tokens":1000,"completion_tokens":10,"total_tokens":1010}`
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"model":"qwen","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n"+
				`data: {"model":"qwen","choices":[],`+usage+"}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"model":"qwen","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+usage+`}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// chatChain819 is the router the daemon builds: a paid default, two named
// endpoints of which one is down, and a twin for the model of that one.
func chatChain819(t *testing.T) chat.Provider {
	t.Helper()
	subs := chat.NewSubProviders()
	add := func(kind, recipient string, fail bool) {
		require.NoError(t, subs.Add(kind, chat.NewClient(modelServer819(t, fail), "k", "paid-default"), recipient))
	}
	add("openrouter", paid819, false)
	add("http:gpu-box", box819, false)
	add("http:down", "http:10.1.2.4", true)
	m := subs.Map()
	router, err := chat.NewRouter(m["openrouter"], []chat.Route{
		{Prefix: "gpu-box/", Provider: chat.NewStripPrefixProvider(m["http:gpu-box"], "gpu-box/"), Name: "http:gpu-box"},
		{Prefix: "down/", Provider: m["http:down"], Name: "http:down"},
	}, chat.WithRouterSubs(m), chat.WithRouterFallbackName("openrouter"))
	require.NoError(t, err)
	return chat.NewFallbackProvider(router, map[string]string{"down/qwen": "gpu-box/qwen"}, zerolog.Nop())
}

// rowsOf819 returns the one text column query selects for project.
func rowsOf819(t *testing.T, db *sql.DB, query, project string) []string {
	t.Helper()
	rows, err := db.Query(query, project)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v string
		require.NoError(t, rows.Scan(&v))
		out = append(out, v)
	}
	require.NoError(t, rows.Err())
	return out
}

func runEndpointRecipient819(t *testing.T, db *sql.DB, usage persistence.TaskLLMUsageRepository, audit persistence.ChatAuditRepository) {
	ctx := context.Background()
	pricingPath := filepath.Join(t.TempDir(), "pricing.yaml")
	require.NoError(t, os.WriteFile(pricingPath, []byte("models:\n  qwen: {input: 1.00, output: 0}\n"), 0o600))
	prices, err := pricing.Load(pricingPath)
	require.NoError(t, err)

	proxy := func(stream bool) func(*testing.T, chat.Provider, string, string) {
		return func(t *testing.T, p chat.Provider, model, project string) {
			s := api.NewServer(api.WithLogger(zerolog.Nop()), api.WithChatProvider(p),
				api.WithLLMUsageRepository(usage), api.WithChatAuditRepository(audit),
				api.WithPricingPath(pricingPath), api.WithExternalAPIBillingProjectID(project))
			body := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, model, stream)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer key-819") // a model call needs a caller (GitHub #1700)
			api.AuthMiddleware(api.AuthConfig{Enabled: true, StaticAPIKeys: map[string][]string{"key-819": nil}})(
				http.HandlerFunc(s.ChatCompletions)).ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.NotContains(t, rec.Body.String(), "10.1.2.3", "the recipient is internal and never in a reply")
		}
	}
	chatTurn := func(t *testing.T, p chat.Provider, model, project string) {
		client := p.(chat.ModelOverridable).WithModel(model)
		a := dispatcher.NewAgent(client, nil, nil, nil, nil,
			dispatcher.WithChatAuditRepo(audit),
			dispatcher.WithSpend(llmspend.New(usage, prices, persistence.TaskLLMUsageSourceDispatcher, "dispatcher",
				llmspend.WithRecipients(func(m string) string { return chat.RecipientFor(p, m) }))))
		res := a.Process(ctx, dispatcher.Request{ChatID: 1, Project: project,
			Messages: []chat.Message{{Role: "user", Content: "hi"}}})
		require.NoError(t, res.Err)
	}

	for _, path := range []struct {
		name string
		call func(*testing.T, chat.Provider, string, string)
	}{{"proxy", proxy(false)}, {"proxy streamed", proxy(true)}, {"dispatcher", chatTurn}} {
		for _, tc := range []struct{ name, model, recipient, costSource string }{
			{"routed", "gpu-box/qwen", box819, persistence.CostSourceNotional},
			{"after model_fallbacks", "down/qwen", box819, persistence.CostSourceNotional},
			{"default provider", "other-model", paid819, persistence.CostSourceComputed},
		} {
			if tc.model == "down/qwen" && path.name != "dispatcher" {
				continue // the proxy never uses model_fallbacks (chat.WithoutModelFallback): its caller owns failures
			}
			t.Run(path.name+"/"+tc.name, func(t *testing.T) {
				project := fmt.Sprintf("p819-%d", time.Now().UnixNano())
				path.call(t, chatChain819(t), tc.model, project)

				var ledger, turns []string
				require.Eventually(t, func() bool { // the proxy records after it replies
					ledger = rowsOf819(t, db, `SELECT recipient || ' ' || cost_source FROM task_llm_usage WHERE project_id = $1`, project)
					turns = rowsOf819(t, db, `SELECT recipient FROM chat_audit_log WHERE project_id = $1`, project)
					return len(ledger) == 1 && len(turns) == 1
				}, 10*time.Second, 20*time.Millisecond)
				assert.Equal(t, tc.recipient+" "+tc.costSource, ledger[0], "the usage row")
				assert.Equal(t, tc.recipient, turns[0], "the chat audit row")
			})
		}
	}
}
