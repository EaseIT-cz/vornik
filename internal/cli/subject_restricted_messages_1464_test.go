package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1464: the report of a restriction counts the messages a person wrote
// in tasks as withheld, and their access report, asked for during the
// restriction, holds each of them once and with its words.
func TestSubjectRestrict1464_TheReportsCountEachMessageOnce(t *testing.T) {
	db := sqlitetest.File(t, "restrict-1464.db")
	repo, msgs := sqlite.NewDataSubjectRepository(db.DB), sqlite.NewTaskMessageRepository(db.DB)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, status, created_at, updated_at) VALUES ('t', 'p', 'COMPLETED', ?, ?)`,
		now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	write := func(author, words string) {
		t.Helper()
		if err := msgs.Insert(ctx, &persistence.TaskMessage{TaskID: "t", AuthorKind: persistence.TaskMessageAuthorOperator, AuthorID: &author,
			MessageKind: persistence.TaskMessageKindMessage, Content: words}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: "ds", DisplayName: "Jane Example"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddIdentifier(ctx, "ds", datasubject.Identifier{Kind: datasubject.KindUserID, Value: "jane",
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	request := func(id string, kind datasubject.RequestKind) datasubject.Request {
		t.Helper()
		r := datasubject.Request{ID: id, SubjectID: "ds", Kind: kind, State: datasubject.StateOpen, OpenedAt: now}
		if err := repo.CreateRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
		if err := r.Verify("operator", "authenticated session", now); err != nil {
			t.Fatal(err)
		}
		return r
	}
	write("console:jane", "JANE-BEFORE")
	write("console:bob", "BOB-WORDS")
	res, err := datasubject.NewRestriction(request("dsr_r", datasubject.RequestRestriction), datasubject.RestrictLegalClaims, "op", now)
	if err != nil {
		t.Fatal(err)
	}
	withheld := func(when string, want int) {
		t.Helper()
		rep, err := restrictionReport(ctx, repo, res)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Withheld) != 1 || rep.Withheld[0].Table != "task_messages" || rep.Withheld[0].Rows != want {
			t.Errorf("%s: withheld = %+v, want %d task message(s)", when, rep.Withheld, want)
		}
	}
	withheld("preview", 1)
	if err := repo.CreateRestriction(ctx, res); err != nil {
		t.Fatal(err)
	}
	withheld("in force", 1)
	write("console:jane", "JANE-DURING")
	withheld("after her next message", 2)

	_, _, blob, _, err := assembleSubjectExport(ctx, repo, request("dsr_a", datasubject.RequestAccess), nil)
	if err != nil {
		t.Fatal(err)
	}
	for words, want := range map[string]int{"JANE-BEFORE": 1, "JANE-DURING": 1, "BOB-WORDS": 0} {
		if got := strings.Count(string(blob), words); got != want {
			t.Errorf("the access report holds %s %d time(s), want %d", words, got, want)
		}
	}
}
