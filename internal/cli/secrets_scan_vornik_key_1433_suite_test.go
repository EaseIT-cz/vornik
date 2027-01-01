package cli

// GitHub #1433: rows stored before the pattern hold Vornik keys; the default
// rules of `vornikctl secrets scan-history` find and mask them, once. Runs on
// both drivers, as the #414 suite does.

import (
	"context"
	"testing"
	"time"
)

func runVornikKeyRowSuite(t *testing.T, rig transcriptRig, project string) {
	ctx := context.Background()
	db := rig.env.db
	const tail = "Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU" // made up
	rows := map[string]struct{ stored, want string }{
		project + "-new":    {"use sk-vornik-ops." + tail + " here", "use [REDACTED:vornik_api_key] here"},
		project + "-old":    {"use sk-swarmd-ops-" + tail + " here", "use [REDACTED:vornik_api_key] here"},
		project + "-prefix": {"the key sk-vornik-Ab was revoked", "the key sk-vornik-Ab was revoked"},
	}
	for id, r := range rows {
		if _, err := db.ExecContext(ctx, `INSERT INTO chat_audit_log
			(id, ts, chat_id, user_id, project_id, user_message, response, tool_calls_json, hallucination_signals_json)
			VALUES ($1, $2, 'telegram:1', '', $3, '', $4, '[]', '')`,
			id, rig.env.bindTime(time.Now().UTC()), project, r.stored); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM chat_audit_log WHERE project_id = $1`, project) })

	for run, wantMatched := range []int{2, 0} {
		res, err := scanChatAuditHistory(ctx, rig.env, det414(t), project, time.Time{}, true, strong414(t), 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.RowsMatched != wantMatched || res.SelectedByType["vornik_api_key"] != wantMatched {
			t.Errorf("run %d matched %d rows, wrote %v; want %d", run+1, res.RowsMatched, res.SelectedByType, wantMatched)
		}
		for id, r := range rows {
			if got := readChat414(t, db, id).response; got != r.want {
				t.Errorf("run %d, row %s: %q, want %q", run+1, id, got, r.want)
			}
		}
	}
}
