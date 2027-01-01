package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1801, found at review: what vornikctl pays for the rewrite of a shared
// record was in no cost record. This is the command's own wiring; the ledger is
// SQLite, which takes the command's PostgreSQL statement as it is. The row must
// say nothing about the record, the person or the project.
func TestSubjectErase1801_ARewriteIsRecordedWithoutItsText(t *testing.T) {
	const person, secret = "jane@example.com", "Jane told Peter the code"
	for name, choices := range map[string]string{
		"used":                 `[{"message":{"role":"assistant","content":"Somebody told Peter the code"}}]`,
		"without a rewrite":    `[]`,
		"with an empty answer": `[{"message":{"role":"assistant","content":""}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"model":"served","choices":%s,"usage":{"prompt_tokens":100,"completion_tokens":10}}`, choices)
			}))
			defer gateway.Close()
			db := sqlitetest.Memory(t)
			cfg := &config.Config{}
			cfg.Chat.Endpoint, cfg.Chat.Model = gateway.URL, "asked"
			deps, wired, err := newRedactDeps(cfg, &erasureDeps{DB: db.DB, Cfg: cfg})
			require.NoError(t, err)
			require.True(t, wired)
			_, err = deps.Rewriter.RewriteWithout(ctx, secret, []string{person})
			require.Equal(t, name == "used", err == nil, "%v", err)

			// Every column as text, so that one added later is looked at too.
			rows, err := db.QueryContext(ctx, `SELECT * FROM task_llm_usage`)
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			cols, err := rows.Columns()
			require.NoError(t, err)
			require.True(t, rows.Next(), "the call left no row")
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			require.NoError(t, rows.Scan(ptrs...))
			require.False(t, rows.Next(), "one call, one row")
			row := map[string]any{}
			for i, c := range cols {
				row[c] = vals[i]
			}
			require.Equal(t, []any{persistence.TaskLLMUsageSourceErasureRewrite, "erasure_rewriter", "served", int64(100), int64(10)},
				[]any{row["source"], row["role"], row["model"], row["prompt_tokens"], row["completion_tokens"]})
			for _, c := range []string{"project_id", "step_id", "task_id", "execution_id", "session_id", "api_key_id"} {
				require.Contains(t, []any{nil, ""}, row[c], "%s must not lead to the record", c)
			}
			require.NotContains(t, fmt.Sprint(row), "Jane")
			require.NotContains(t, fmt.Sprint(row), person)
		})
	}
}
