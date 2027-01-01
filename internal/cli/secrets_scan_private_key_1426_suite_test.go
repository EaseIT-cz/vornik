package cli

// GitHub #1426: rows whose private key lost only its BEGIN line kept the key,
// and the default rules of `vornikctl secrets scan-history` did not find it.
// Runs on both drivers, as the #414 suite does.

import (
	"context"
	"crypto/rand"
	"encoding/pem"
	"strings"
	"testing"
	"time"
)

func runOldPrivateKeyRowSuite(t *testing.T, rig transcriptRig, project string) {
	ctx := context.Background()
	db := rig.env.db
	der := make([]byte, 900)
	if _, err := rand.Read(der); err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})), "\n")
	const mark = "[REDACTED:private_key_block]"
	lines := strings.SplitAfter(body, "\n")
	lines[1] = "[REDACTED:entropy]\n" // what the entropy rule caught then

	id := project + "-old"
	if _, err := db.ExecContext(ctx, `INSERT INTO chat_audit_log
		(id, ts, chat_id, user_id, project_id, user_message, response, tool_calls_json, hallucination_signals_json)
		VALUES ($1, $2, 'telegram:1', '', $3, '', $4, '[]', '')`,
		id, rig.env.bindTime(time.Now().UTC()), project, "before\n"+mark+"\n"+strings.Join(lines, "")+"after"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM chat_audit_log WHERE project_id = $1`, project) })

	for run, wantMatched := range []int{1, 0} {
		res, err := scanChatAuditHistory(ctx, rig.env, det414(t), project, time.Time{}, true, strong414(t), 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.RowsMatched != wantMatched || res.SelectedByType["private_key_remainder"] != wantMatched {
			t.Errorf("run %d matched %d rows, wrote %v; want %d", run+1, res.RowsMatched, res.SelectedByType, wantMatched)
		}
		if got, want := readChat414(t, db, id).response, "before\n[REDACTED:private_key_remainder]\nafter"; got != want {
			t.Errorf("run %d left %q, want %q", run+1, got, want)
		}
	}
}
