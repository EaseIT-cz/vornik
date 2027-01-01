//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1494. Her chat turn and Bob's use one system prompt that names her. The
// first run deletes her turn, and then cannot mask the prompt. The second run had
// nothing left that led to the prompt or to the tool checks: it changed nothing and
// reported a complete erasure.
func TestIntegrationErase1494_ASecondRunFinishesWhatTheFirstCouldNot(t *testing.T) {
	const fails = `CREATE OR REPLACE FUNCTION q97_fail() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'q97 disk full'; END $$ LANGUAGE plpgsql`
	for name, c := range map[string]struct{ before, after []string }{
		"moving another turn fails": {
			[]string{fails, `CREATE TRIGGER q97_fail BEFORE UPDATE ON chat_audit_log FOR EACH ROW EXECUTE FUNCTION q97_fail()`},
			[]string{`DROP TRIGGER q97_fail ON chat_audit_log`}},
		"masking the tool checks fails": {
			[]string{fails, `CREATE TRIGGER q97_fail BEFORE UPDATE ON intent_verdicts FOR EACH ROW EXECUTE FUNCTION q97_fail()`},
			[]string{`DROP TRIGGER q97_fail ON intent_verdicts`}},
		"another person's task runs": {
			[]string{`INSERT INTO tasks (id, project_id, status, payload, chat_turn_id) VALUES ('q97-t-bob', 'q97', 'RUNNING', '{}', 'q97-turn-bob')`},
			[]string{`UPDATE tasks SET status = 'COMPLETED' WHERE id = 'q97-t-bob'`}},
	} {
		for _, linked := range []datasubject.Exclusivity{datasubject.ExclusiveRow, datasubject.SharedRow} {
			t.Run(name+"/"+string(linked), func(t *testing.T) {
				p := newPerson1397(t)
				t.Cleanup(func() { p.exec(`DROP FUNCTION IF EXISTS q97_fail CASCADE`) })
				const prompt = "q97 You help Jane Doe and Bob"
				hash := persistence.HashChatSystemPrompt(prompt)
				p.exec(`INSERT INTO chat_system_prompts (hash, body) VALUES ($1, $2)`, hash, prompt)
				for id, who := range map[string]string{"q97-turn-bob": "telegram:970002", "q97-turn": "telegram:970001"} {
					p.exec(`INSERT INTO chat_audit_log (id, ts, chat_id, user_id, project_id, role_used, model, system_prompt_hash, user_message, tool_calls_json, response, iterations, duration_ms, cost_usd)
						VALUES ($1, NOW(), '-5', $2, 'q97', 'r', 'm', $3, 'hi', '[]', 'ho', 1, 1, 0)`, id, who, hash)
				}
				p.exec(`INSERT INTO intent_verdicts (id, project_id, chat_id, tool_name, tool_args, heuristic_risk, heuristic_rec, final_risk, final_rec)
					VALUES ('q97-v', 'q97', 970001, 't', 'to Jane Doe', 'low', 'allow', 'low', 'allow')`)
				if err := p.repo.AddLink(context.Background(), "ds_w42_a", datasubject.Link{Table: datasubject.TableChatAuditLog, RowID: "q97-turn",
					Source: datasubject.SourceAuthenticated, Confidence: datasubject.ConfidenceCertain, Exclusivity: linked}); err != nil {
					t.Fatal(err)
				}
				// As the command does before a run (rememberOwned).
				if err := p.repo.AddIdentifier(context.Background(), "ds_w42_a", datasubject.Identifier{Kind: datasubject.KindChannel, Value: "telegram:970001",
					Source: datasubject.SourceAuthenticated, Confidence: datasubject.ConfidenceCertain}); err != nil {
					t.Fatal(err)
				}
				run := func(steps []string) *datasubject.ErasureResult {
					for _, q := range steps {
						p.exec(q)
					}
					res, _ := p.tryErase()
					report, err := json.Marshal(map[string]any{"result": res})
					if err != nil {
						t.Fatal(err)
					}
					p.exec(`INSERT INTO data_subject_requests (id, subject_id, kind, state, report_json) VALUES ('q97-req', 'ds_w42_a', 'erasure', 'verified', $1)
						ON CONFLICT (id) DO UPDATE SET report_json = EXCLUDED.report_json`, string(report))
					return res
				}
				if res := run(c.before); res.Complete() {
					t.Fatal("the first run says it is complete")
				}
				if res := run(nil); res.Complete() {
					t.Fatal("a run with the same obstacle says it is complete")
				}
				if res := run(c.after); !res.Complete() {
					t.Fatalf("the last run: deferred %+v, failed %+v", res.Deferred, res.Failed)
				}
				if got := p.text(`SELECT string_agg(body, ' | ') FROM chat_system_prompts WHERE body LIKE '%q97%'`); got != "q97 You help [person removed] and Bob" {
					t.Errorf("after a complete erasure the stored prompts read %q", got)
				}
				if got := p.text(`SELECT p.body FROM chat_audit_log c JOIN chat_system_prompts p ON p.hash = c.system_prompt_hash WHERE c.id = 'q97-turn-bob'`); !strings.HasSuffix(got, "and Bob") {
					t.Errorf("Bob's turn has the prompt %q", got)
				}
				if got := p.text(`SELECT COALESCE(chat_id, 0) || tool_args FROM intent_verdicts WHERE id = 'q97-v'`); got != "0to [person removed]" {
					t.Errorf("the tool check reads %q", got)
				}
			})
		}
	}
}
