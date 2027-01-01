package repotest

import (
	"context"
	"slices"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// restricted1464 is one person whose processing gets restricted, and a task
// that others work in too.
type restricted1464 struct {
	*transcriptFixture
	s                *subjectstore.Repository
	msgs             persistence.TaskMessageRepository
	task, subj, jane string
	n                string
}

// write stores a message the way every channel does and returns its id.
func (c *restricted1464) write(author string, meta string) string {
	c.t.Helper()
	m := &persistence.TaskMessage{ID: uniqueID("m1464"), TaskID: c.task, AuthorKind: persistence.TaskMessageAuthorOperator,
		MessageKind: persistence.TaskMessageKindMessage, Content: "words of " + author}
	if author != "" {
		m.AuthorID = &author
	}
	if meta != "" {
		m.Metadata = []byte(meta)
	}
	if err := c.msgs.Insert(c.ctx, m); err != nil {
		c.t.Fatalf("message of %q: %v", author, err)
	}
	return m.ID
}

// expect compares which messages a model or an agent can read.
func (c *restricted1464) expect(when string, used, withheld []string) {
	c.t.Helper()
	got, err := c.msgs.List(c.ctx, persistence.TaskMessageFilter{TaskID: c.task, Limit: 100, WithholdRestricted: true})
	if err != nil {
		c.t.Fatal(err)
	}
	visible := func(id string) bool {
		return slices.ContainsFunc(got, func(m *persistence.TaskMessage) bool { return m.ID == id })
	}
	for i, id := range used {
		if !visible(id) {
			c.t.Errorf("%s: message %d of others is withheld", when, i)
		}
	}
	for i, id := range withheld {
		if visible(id) {
			c.t.Errorf("%s: message %d of the restricted person is still in use", when, i)
		}
	}
	if len(got) != len(used) {
		c.t.Errorf("%s: %d messages in use, want %d", when, len(got), len(used))
	}
}

func (c *restricted1464) restrict() datasubject.Restriction {
	c.t.Helper()
	req := datasubject.Request{ID: uniqueID("dsr"), SubjectID: c.subj, Kind: datasubject.RequestRestriction, State: datasubject.StateVerified, OpenedAt: time.Now()}
	if err := c.s.CreateRequest(c.ctx, req); err != nil {
		c.t.Fatal(err)
	}
	res := datasubject.Restriction{ID: uniqueID("dsx"), SubjectID: c.subj, RequestID: req.ID,
		Ground: datasubject.RestrictAccuracyContested, RestrictedBy: "op", RestrictedAt: time.Now()}
	if err := c.s.CreateRestriction(c.ctx, res); err != nil {
		c.t.Fatal(err)
	}
	return res
}

func (c *restricted1464) lift(res datasubject.Restriction) {
	c.t.Helper()
	if err := res.Lift("op", "accuracy verified", true, "", time.Now()); err != nil {
		c.t.Fatal(err)
	}
	if err := c.s.SaveRestrictionLift(c.ctx, res); err != nil {
		c.t.Fatal(err)
	}
}

// RunRestrictedMessagesSuite proves that a restriction (Art 18) covers the
// messages a person wrote in tasks: those from before, those written while it
// holds, and those of an identity recorded later; that nobody else's message is
// withheld; and that a lift ends it (GitHub #1464).
func RunRestrictedMessagesSuite(t *testing.T, s *subjectstore.Repository, msgs persistence.TaskMessageRepository, db SQLExec) {
	ctx := context.Background()
	n := uniqueID("x")
	c := &restricted1464{transcriptFixture: &transcriptFixture{t: t, ctx: ctx, db: db, proj: uniqueID("p1464"), base: time.Now().UTC().Add(-time.Hour)},
		s: s, msgs: msgs, task: "task" + n, subj: "ds" + n, jane: "jane" + n, n: n}
	const telegram = `{"source":"telegram","chat_id":1}`
	c.exec(`INSERT INTO users (id, display_name, created_at) VALUES ($1, 'Jane Doe', $2)`, c.jane, c.at(0))
	c.exec(`INSERT INTO users (id, display_name, created_at) VALUES ($1, 'Jane Doe', $2)`, c.jane+"-2", c.at(0))
	c.exec(`INSERT INTO user_identities (id, user_id, channel, external_id, created_at) VALUES ($1, $2, 'oidc', $3, $4)`, "idn"+n, c.jane+"-2", "sub"+n, c.at(0))
	c.task1464()
	if err := s.CreateSubject(ctx, datasubject.Subject{ID: c.subj, DisplayName: "Jane Doe"}); err != nil {
		t.Fatal(err)
	}
	c.identify(datasubject.KindUserID, c.jane)
	c.identify("username", "@rider"+n)

	hers := []string{c.write("console:"+c.jane, "")}
	others := []string{c.write("console:bob"+n, ""), c.write("", "")}
	slack, second := c.write("slack:U"+n, ""), c.write("console:"+c.jane+"-2", "")
	c.expect("before", append([]string{slack, second}, append(hers, others...)...), nil)

	res := c.restrict()
	c.expect("restricted", append([]string{slack, second}, others...), hers)

	hers = append(hers, c.write("console:"+c.jane, ""), c.write("rider"+n, telegram))
	others = append(others, c.write("console:bob"+n, ""), c.write("rider"+n, ""), c.write("", ""))
	c.expect("written while restricted", append([]string{slack, second}, others...), hers)

	c.identify(datasubject.KindChannel, "slack:U"+n)
	hers = append(hers, slack)
	c.expect("a chat identity recorded later", append([]string{second}, others...), hers)
	if err := s.AddLink(ctx, c.subj, datasubject.Link{Table: datasubject.TableUserIdentities, RowID: "idn" + n,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
		t.Fatal(err)
	}
	hers = append(hers, second)
	c.expect("a sign-in linked later", others, hers)

	c.lift(res)
	c.expect("lifted", append(others, hers...), nil)
	late := c.write("console:"+c.jane, "")
	if links, err := s.ListLinks(ctx, c.subj); err != nil || slices.ContainsFunc(links, func(l datasubject.Link) bool { return l.RowID == late }) {
		t.Errorf("a message written after the lift got a link (%v)", err)
	}
	c.restrict()
	c.expect("restricted again", others, append(hers, late))
}

func (c *restricted1464) task1464() {
	c.transcriptFixture.task(c.task, "", "", persistence.TaskStatusCompleted, nil)
}

func (c *restricted1464) identify(kind, value string) {
	c.t.Helper()
	if err := c.s.AddIdentifier(c.ctx, c.subj, datasubject.Identifier{Kind: kind, Value: value,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		c.t.Fatal(err)
	}
}
