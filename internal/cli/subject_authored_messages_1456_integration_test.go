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
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #1456: an erasure kept the text and the author of every message a
// person had written in a colleague's task. Found at production (counts on a
// live installation); this drives the command's own steps on PostgreSQL, twice,
// because the first run meets a task that still runs.
func TestSubjectErase1456_MessagesInOtherPeoplesTasks(t *testing.T) {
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
	settled, running := id("settled"), id("running")
	exec(`INSERT INTO users (id, display_name) VALUES ($1, 'Jane Doe'), ($2, 'Bob')`, jane, bob)
	exec(`INSERT INTO tasks (id, project_id, status, created_by_actor) VALUES ($1, 'p1456', 'COMPLETED', $3), ($2, 'p1456', 'RUNNING', $3)`,
		settled, running, "user:"+bob)
	message := func(row, task string, author any, content string, parent any) {
		exec(`INSERT INTO task_messages (id, task_id, author_kind, author_id, message_kind, content, parent_id) VALUES ($1, $2, 'operator', $3, 'message', $4, $5)`,
			id(row), task, author, content, parent)
	}
	message("m1", settled, "console:"+jane, "use the blue one", nil)
	message("m2", settled, "console:"+bob, "the blue one it is", id("m1")) // an answer: the foreign key keeps m1
	message("m3", settled, nil, "nobody's words", nil)
	message("m4", running, "session:"+jane, "and hurry", nil)
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: subj, DisplayName: "Jane Doe"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddIdentifier(ctx, subj, datasubject.Identifier{Kind: datasubject.KindUserID, Value: jane,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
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
	run := func() (*datasubject.ErasurePlan, *datasubject.ErasureResult) {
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
		ex, err := newSubjectExecutor(&erasureDeps{Repo: repo, DB: db, Cfg: &config.Config{}, Root: t.TempDir()}, req.ID)
		if err != nil {
			t.Fatal(err)
		}
		res, err := ex.Execute(ctx, plan)
		if err != nil {
			t.Fatalf("%v: %+v", err, res)
		}
		return plan, res
	}
	read := func(row string) (author, content string) {
		t.Helper()
		if err := db.QueryRow(`SELECT COALESCE(author_id, ''), content FROM task_messages WHERE id = $1`, id(row)).Scan(&author, &content); err != nil {
			t.Fatal(err)
		}
		return author, content
	}
	const removed = "[message removed at the request of a participant on "

	plan, res := run()
	planned := map[string]bool{}
	for _, a := range plan.Actions { // what the preview prints
		planned[a.RowID] = a.Table == datasubject.TableTaskMessages && a.Disposition == datasubject.DispositionRedact
	}
	if !planned[id("m1")] || !planned[id("m4")] || planned[id("m2")] || planned[id("m3")] || !plan.MayLeaveResidual() {
		t.Fatalf("plan = %+v", plan.Actions)
	}
	if !strings.Contains(strings.Join(plan.Limitations, "\n"), "are stored without a known author") {
		t.Errorf("the report does not say that a message has no author: %q", plan.Limitations)
	}
	if !slices.Contains(plan.Limitations, datasubject.LimitationRunCopies) {
		t.Errorf("the report does not speak of the copies in the task's runs: %q", plan.Limitations)
	}
	if a, c := read("m1"); a != "removed-participant-1" || !strings.HasPrefix(c, removed) {
		t.Errorf("her message = %q / %q", a, c)
	}
	if a, c := read("m2"); a != "console:"+bob || c != "the blue one it is" {
		t.Errorf("Bob's answer = %q / %q", a, c)
	}
	if a, c := read("m3"); a != "" || c != "nobody's words" {
		t.Errorf("the message without an author = %q / %q", a, c)
	}
	if _, c := read("m4"); c != "and hurry" {
		t.Errorf("a message of a running task = %q", c)
	}
	deferred := false
	for _, d := range res.Deferred {
		deferred = deferred || d.RowID == id("m4") && d.LiveTaskID == running
	}
	if !deferred {
		t.Errorf("deferred = %+v", res.Deferred)
	}

	exec(`UPDATE tasks SET status = 'COMPLETED' WHERE id = $1`, running)
	run()
	if a, c := read("m4"); a != "removed-participant-1" || !strings.HasPrefix(c, removed) {
		t.Errorf("after the task ended, her message = %q / %q", a, c)
	}
}

// Under Art 17(1)(d) nothing of a shared row may stay, so the message is deleted.
// One that has an answer cannot be: the run must say that it failed, never that
// the request is complete.
func TestSubjectErase1456_WithoutDiscretionTheMessageIsDeleted(t *testing.T) {
	ctx := context.Background()
	db := dbcovOpen(t)
	repo := postgres.NewDataSubjectRepository(db)
	n := time.Now().UnixNano()
	id := func(p string) string { return fmt.Sprintf("%s-%d", p, n) }
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: id("ds"), DisplayName: "Jane Doe"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddIdentifier(ctx, id("ds"), datasubject.Identifier{Kind: datasubject.KindUserID, Value: id("jane"),
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (id, project_id, status) VALUES ($1, 'p1456', 'COMPLETED')`, id("t")); err != nil {
		t.Fatal(err)
	}
	for _, m := range [][3]any{{id("answered"), id("jane"), nil}, {id("reply"), id("bob"), id("answered")}, {id("alone"), id("jane"), nil}} {
		if _, err := db.Exec(`INSERT INTO task_messages (id, task_id, author_kind, author_id, message_kind, content, parent_id)
			VALUES ($1, $2, 'operator', 'console:' || $3::text, 'message', 'words', $4)`, m[0], id("t"), m[1], m[2]); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := buildErasurePlan(ctx, repo, datasubject.Request{ID: id("req"), SubjectID: id("ds"), Kind: datasubject.RequestErasure,
		State: datasubject.StateVerified, VerifiedAt: time.Now(), VerifiedBy: "op", ErasureGround: datasubject.GroundUnlawfulProcessing})
	if err != nil {
		t.Fatal(err)
	}
	ex, err := newSubjectExecutor(&erasureDeps{Repo: repo, DB: db, Cfg: &config.Config{}, Root: t.TempDir()}, id("req"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := ex.Execute(ctx, plan)
	if err == nil || res.Complete() || len(res.Failed) != 1 || res.Failed[0].RowID != id("answered") {
		t.Errorf("err = %v, failed = %+v", err, res.Failed)
	}
	var left string
	if err := db.QueryRow(`SELECT string_agg(id, ',' ORDER BY id) FROM task_messages WHERE task_id = $1`, id("t")).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != id("answered")+","+id("reply") {
		t.Errorf("left = %s", left)
	}
}

// GitHub #1464: during a restriction the messages have stored links. The erasure
// must plan and treat each of them once, as without the restriction.
func TestSubjectErase1464_UnderARestrictionEachMessageOnce(t *testing.T) {
	ctx := context.Background()
	db := dbcovOpen(t)
	repo, msgs := postgres.NewDataSubjectRepository(db), postgres.NewTaskMessageRepository(db)
	n := time.Now().UnixNano()
	id := func(p string) string { return fmt.Sprintf("%s-%d", p, n) }
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: id("ds"), DisplayName: "Jane Doe"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddIdentifier(ctx, id("ds"), datasubject.Identifier{Kind: datasubject.KindUserID, Value: id("jane"),
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (id, project_id, status) VALUES ($1, 'p1464', 'COMPLETED')`, id("t")); err != nil {
		t.Fatal(err)
	}
	author := "console:" + id("jane")
	write := func(m string) {
		t.Helper()
		if err := msgs.Insert(ctx, &persistence.TaskMessage{ID: id(m), TaskID: id("t"), AuthorKind: persistence.TaskMessageAuthorOperator,
			AuthorID: &author, MessageKind: persistence.TaskMessageKindMessage, Content: "words"}); err != nil {
			t.Fatal(err)
		}
	}
	write("before")
	restrict := datasubject.Request{ID: id("dsr"), SubjectID: id("ds"), Kind: datasubject.RequestRestriction, State: datasubject.StateVerified, OpenedAt: time.Now()}
	if err := repo.CreateRequest(ctx, restrict); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateRestriction(ctx, datasubject.Restriction{ID: id("dsx"), SubjectID: id("ds"), RequestID: restrict.ID,
		Ground: datasubject.RestrictLegalClaims, RestrictedBy: "op", RestrictedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	write("during")
	plan, err := buildErasurePlan(ctx, repo, datasubject.Request{ID: id("req"), SubjectID: id("ds"), Kind: datasubject.RequestErasure,
		State: datasubject.StateVerified, VerifiedAt: time.Now(), VerifiedBy: "op", ErasureGround: datasubject.GroundConsentWithdrawn})
	if err != nil {
		t.Fatal(err)
	}
	planned := map[string]int{}
	for _, a := range plan.Actions {
		if a.Table == datasubject.TableTaskMessages {
			planned[a.RowID]++
			if a.Disposition != datasubject.DispositionRedact {
				t.Errorf("%s: disposition %s", a.RowID, a.Disposition)
			}
		}
	}
	if len(planned) != 2 || planned[id("before")] != 1 || planned[id("during")] != 1 {
		t.Errorf("planned = %v", planned)
	}
}
