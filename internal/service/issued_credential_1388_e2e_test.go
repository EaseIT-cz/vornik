package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/telegram"
)

// GitHub #1388: the secrets check knows a password by its length and shape, so
// a short one stayed readable where the agent repeated it: in the task's
// conversation, which is made from the step's result. The value is known, so it
// is masked by the value.
//
// Found at: review, observed at production (a stored conversation). This runs
// the real Execute loop over SQLite, reads every table, and what a group with
// full notices was sent.
func TestIssuedPassword_1388_AShortOneIsNotKeptInTheResult(t *testing.T) {
	for name, password := range map[string]string{"plain": "kx7Pq2", "escaped in JSON": `k"7<q\2`} {
		t.Run(name, func(t *testing.T) {
			s := textService1383("mcp__pages__pages_publish_page", password)
			d := start1383(t, s)
			ctx := context.Background()
			var result map[string]any
			require.NoError(t, json.Unmarshal([]byte(s.result(t)), &result))
			result["message"] = "Your page is ready, the code is " + password + "."
			result["closure_request"] = map[string]any{"summary": "Page ready, code " + password}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			d.rt.result = string(raw)
			require.NoError(t, d.watchers.Watch(ctx, "t1", -555))
			var full telegram.Update
			require.NoError(t, json.Unmarshal([]byte(`{"update_id":1,"message":{"message_id":1,"from":{"id":777},"chat":{"id":-555,"type":"group"},"text":"/verbose full"}}`), &full))
			require.NoError(t, d.c.TelegramBot.HandleUpdate(ctx, &full))

			d.run(persistence.TaskStatusCompleted)

			everything := databaseText1388(t, d.db)
			require.Contains(t, everything, "Page ready", "the result is kept")
			for _, form := range executor.CarriedCredentialForms(password) {
				require.Empty(t, linesWith1388(everything, form))
			}
			request1383(t, d, -555, "Status: Completed") // the group got its full notice
			for _, sent := range d.w.at("telegram request") {
				if !strings.Contains(sent, `"chat_id":777`) {
					for _, form := range executor.CarriedCredentialForms(password) {
						require.NotContains(t, sent, form)
					}
				}
			}
			// The person still gets it, in the private chat.
			require.Contains(t, request1383(t, d, 777, s.label)["text"], password)
		})
	}
}

// databaseText1388 is every value of every table, a line each.
func databaseText1388(t *testing.T, db *sql.DB) string {
	t.Helper()
	column := func(rows *sql.Rows, err error) (out []string) {
		require.NoError(t, err)
		defer func() { require.NoError(t, rows.Close()) }()
		cols, err := rows.Columns()
		require.NoError(t, err)
		for rows.Next() {
			values, into := make([]sql.NullString, len(cols)), make([]any, len(cols))
			for i := range values {
				into[i] = &values[i]
			}
			require.NoError(t, rows.Scan(into...))
			for i, v := range values {
				if v.Valid {
					out = append(out, cols[i]+"="+v.String)
				}
			}
		}
		require.NoError(t, rows.Err())
		return out
	}
	var all []string
	for _, table := range column(db.Query("SELECT name AS t FROM sqlite_master WHERE type = 'table'")) {
		name := strings.TrimPrefix(table, "t=")
		for _, v := range column(db.Query(`SELECT * FROM "` + name + `"`)) {
			all = append(all, name+"."+v)
		}
	}
	return strings.Join(all, "\n")
}

// linesWith1388 keeps a failure readable.
func linesWith1388(text, part string) (out []string) {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, part) {
			out = append(out, line)
		}
	}
	return out
}
