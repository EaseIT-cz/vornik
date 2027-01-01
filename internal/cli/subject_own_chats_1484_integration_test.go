//go:build integration

package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #1484: an erasure left every chat of a person that no administrator had
// linked, and the assistant's memory of it. Found by review; this drives the
// command's own steps on PostgreSQL. The first run cannot reach the conversations and
// notes, as when it breaks off: by then the turns that lead to them are gone, and
// the second run must still find them.
func TestSubjectErase1484_ChatsWithoutALink(t *testing.T) {
	ctx := context.Background()
	db := dbcovOpen(t)
	repo := postgres.NewDataSubjectRepository(db)
	n := time.Now().UnixNano()
	id := func(p string) string { return fmt.Sprintf("%s-%d", p, n) }
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	jane, bob, subj := id("jane"), id("bob"), id("ds")
	number, group, web, canonical := fmt.Sprint(n), "T/C"+id("g")+"#1.1", "member@"+jane+"#p:c", "github:"+id("jane")
	exec(`INSERT INTO users (id, display_name) VALUES ($1, 'Jane Doe'), ($2, 'Bob')`, jane, bob)
	exec(`INSERT INTO user_identities (id, user_id, channel, external_id) VALUES ($1, $2, 'slack', $3)`, id("idn"), jane, id("U"))
	exec(`INSERT INTO operator_identity_link (channel_speaker_id, operator_id, linked_by) VALUES ($1, $2, 'cli')`, "slack:"+id("U"), canonical)
	exec(`INSERT INTO operator_profile (operator_id, notes) VALUES ($1, 'likes blue'), ($2, 'likes red')`, canonical, "account:"+bob)
	for row, c := range map[string][2]string{"web": {"web-chat:" + web, "user:" + jane}, "tg": {number, "telegram:" + number},
		"group": {"slack:" + group, "slack:" + id("U")}, "bob": {"slack:" + group, "slack:" + id("V")}} {
		exec(`INSERT INTO chat_audit_log (id, chat_id, user_id, project_id, role_used, model, user_message, response) VALUES ($1, $2, $3, 'p1484', 'lead', 'm', 'words', 'an answer')`,
			id(row), c[0], c[1])
	}
	for _, c := range [][2]string{{"webchat", web}, {"telegram", number}, {"slack", group}, {"webchat", "member@" + bob + "#p:c"}} {
		exec(`INSERT INTO channel_sessions (kind, session_id, history) VALUES ($1, $2, '[{"role":"user","content":"words"}]')`, c[0], c[1])
	}
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: subj, DisplayName: "Jane Doe"}); err != nil {
		t.Fatal(err)
	}
	for kind, value := range map[string]string{datasubject.KindUserID: jane, datasubject.KindChannel: "telegram:" + number} {
		if err := repo.AddIdentifier(ctx, subj, datasubject.Identifier{Kind: kind, Value: value,
			Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
			t.Fatal(err)
		}
	}
	// Her sign-in: with it the first run removes her Slack identity.
	if err := repo.AddLink(ctx, subj, datasubject.Link{Table: datasubject.TableUserIdentities, RowID: id("idn"),
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	req := datasubject.Request{ID: id("req"), SubjectID: subj, Kind: datasubject.RequestErasure, State: datasubject.StateOpen, OpenedAt: now,
		ErasureGround: datasubject.GroundConsentWithdrawn}
	if err := repo.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := req.Verify("operator", "test", now); err != nil {
		t.Fatal(err)
	}
	oldApply := subjectEraseApply
	subjectEraseApply = true
	defer func() { subjectEraseApply = oldApply }()
	run := func(reach func(datasubject.Action) bool) *datasubject.ErasurePlan {
		t.Helper()
		plan, err := buildErasurePlan(ctx, repo, req)
		if err != nil {
			t.Fatal(err)
		}
		scope, err := repo.PersonScope(ctx, subj)
		if err != nil {
			t.Fatal(err)
		}
		if err := rememberOwned(ctx, repo, plan, scope); err != nil {
			t.Fatal(err)
		}
		part := *plan
		part.Actions = slices.DeleteFunc(slices.Clone(plan.Actions), func(a datasubject.Action) bool { return !reach(a) })
		ex, err := newSubjectExecutor(&erasureDeps{Repo: repo, DB: db, Cfg: &config.Config{}, Root: t.TempDir()}, req.ID)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := ex.Execute(ctx, &part); err != nil {
			t.Fatalf("%v: %+v", err, res)
		}
		return plan
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := db.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	hers := []string{"webchat/" + web, "telegram/" + number, "slack/" + group, canonical}
	apart := func(a datasubject.Action) bool {
		return a.Table == datasubject.TableChannelSessions || a.Table == datasubject.TableOperatorProfile
	}
	planned := func(p *datasubject.ErasurePlan) (out []string) {
		for _, a := range p.Actions {
			if apart(a) {
				out = append(out, a.RowID)
			}
		}
		slices.Sort(out)
		return out
	}
	slices.Sort(hers)

	plan := run(func(a datasubject.Action) bool { return !apart(a) })
	if got := planned(plan); !slices.Equal(got, hers) {
		t.Errorf("the preview shows %q, want %q", got, hers)
	}
	if !strings.Contains(strings.Join(plan.Limitations, "\n"), "that other records also support stays, with its description and its search vector") {
		t.Errorf("the report does not speak of the knowledge graph's vectors: %q", plan.Limitations)
	}
	if got := count(`SELECT count(*) FROM chat_audit_log WHERE id IN ($1, $2)`, id("web"), id("tg")); got != 0 {
		t.Errorf("%d of her turns in chats of hers alone are left", got)
	}
	if got := count(`SELECT count(*) FROM chat_audit_log WHERE id = $1 AND user_id LIKE 'removed-participant-%' AND user_message LIKE '[message removed%'`, id("group")); got != 1 {
		t.Error("her turn in the group is as it was")
	}
	if got := count(`SELECT count(*) FROM chat_audit_log WHERE id = $1 AND user_message = 'words'`, id("bob")); got != 1 {
		t.Error("Bob's turn in the group was changed")
	}

	if got := planned(run(func(datasubject.Action) bool { return true })); !slices.Equal(got, hers) {
		t.Errorf("the second run plans %q, want %q", got, hers)
	}
	if got := count(`SELECT count(*) FROM channel_sessions WHERE kind || '/' || session_id IN ($1, $2, $3)`, "webchat/"+web, "telegram/"+number, "slack/"+group); got != 0 {
		t.Errorf("%d of her conversations are left", got)
	}
	if got := count(`SELECT count(*) FROM operator_profile WHERE operator_id = $1`, canonical); got != 0 {
		t.Error("the notes about her are left")
	}
	if got := count(`SELECT (SELECT count(*) FROM operator_profile WHERE operator_id = $1) + (SELECT count(*) FROM channel_sessions WHERE session_id = $2)`,
		"account:"+bob, "member@"+bob+"#p:c"); got != 2 {
		t.Error("something of Bob's is gone")
	}
}
