package repotest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// scopeOnly erases planned rows only: on SQLite the rest of an erasure is
// refused, and it is not what this suite is about.
type scopeOnly struct {
	datasubject.PersonRecords // PersonScope is the store's own
}

func (scopeOnly) DeletePersonRows(context.Context, datasubject.PersonScope, []string, []string) (map[string]int, error) {
	return nil, nil
}
func (scopeOnly) MaskNamed(context.Context, datasubject.MaskFunc) (datasubject.MaskedRecord, error) {
	return datasubject.MaskedRecord{}, nil
}
func (scopeOnly) MaskChatCopies(context.Context, datasubject.PersonScope, datasubject.MaskFunc) (datasubject.MaskedRecord, error) {
	return datasubject.MaskedRecord{}, nil
}
func (scopeOnly) MaskTask(context.Context, string, datasubject.MaskFunc) (datasubject.MaskedRecord, error) {
	return datasubject.MaskedRecord{}, nil
}
func (scopeOnly) RunRowsLeft(context.Context) (map[string]int, error) { return nil, nil }

type noFiles struct{}

func (noFiles) EraseArtifact(context.Context, string) (datasubject.ArtifactErasureCounts, error) {
	return datasubject.ArtifactErasureCounts{}, errors.New("no artifact in this test")
}
func (noFiles) EraseDocument(context.Context, string) (datasubject.ArtifactErasureCounts, string, error) {
	return datasubject.ArtifactErasureCounts{}, "", errors.New("no document in this test")
}

type identifierValues []string

func (v identifierValues) Identifiers(context.Context, string) ([]string, error) { return v, nil }

// authored1456 is one person with their messages (want) and other people's.
type authored1456 struct {
	*transcriptFixture
	s          *subjectstore.Repository
	subj, task string
	want       []string
	kept       map[string]string // id to author
	ids        identifierValues
}

// rows is the sorted ids of the links.
func (c *authored1456) rows(links []datasubject.Link) (out []string) {
	for _, l := range links {
		out = append(out, l.RowID)
		if l.ProjectID != c.proj {
			c.t.Errorf("%s is given to project %q", l.RowID, l.ProjectID)
		}
	}
	slices.Sort(out)
	return out
}

// RunAuthoredMessagesSuite proves that a message a person wrote in somebody else's task is
// in their access report and goes with their erasure, whatever form its author
// was stored in; every other message stays (GitHub #1456, found at production).
func RunAuthoredMessagesSuite(t *testing.T, s *subjectstore.Repository, db SQLExec) {
	ctx := context.Background()
	f := &transcriptFixture{t: t, ctx: ctx, db: db, proj: uniqueID("p1456"), base: time.Now().UTC().Add(-time.Hour)}
	n := uniqueID("x")
	jane, bob, key, subj, task := "jane"+n, "bob"+n, "key"+n, "ds"+n, "task"+n
	hash := apikey.Hash(n)
	f.exec(`INSERT INTO users (id, display_name, created_at) VALUES ($1, 'Jane Doe', $3), ($2, 'Bob', $3)`, jane, bob, f.at(0))
	f.exec(`INSERT INTO api_keys (id, project_id, name, key_hash, key_prefix, created_at) VALUES ($1, $2, 'laptop', $3, 'sk', $4)`, key, f.proj, hash, f.at(0))
	f.exec(`INSERT INTO user_identities (id, user_id, channel, external_id, created_at) VALUES ($1, $2, 'api_key', $3, $4)`, "idn"+n, jane, key, f.at(0))
	f.task(task, "", "", persistence.TaskStatusCompleted, nil)

	c := &authored1456{transcriptFixture: f, s: s, subj: subj, task: task}
	noAuthor0, nameOnly0, err := s.UnattributedMessages(ctx, subj) // of other tests
	if err != nil {
		t.Fatal(err)
	}
	telegram := sp(`{"source":"telegram","chat_id":1}`)
	hers := []struct {
		author string
		meta   *string
	}{
		{"console:" + jane, nil}, {"session:" + jane, nil}, {"api_key_id:" + key, nil}, {"api_key_sha256:" + hash[:16], nil},
		{"tg:77" + n, nil}, {"slack:U" + n, nil}, {"rider" + n, telegram},
	}
	others := []struct {
		author string
		meta   *string
	}{
		{"console:" + bob, nil}, {"session:" + jane + "2", nil}, {"api_key_sha256:ffffffffffffffff", nil}, {"tg:78" + n, telegram},
		{"rider" + n, nil},     // a text that a client sent before #432
		{"Jane Doe", nil},      // another Jane
		{"Jane" + n, telegram}, // her name, and somebody's username
		{"", nil},
	}
	var want []string
	for i, m := range hers {
		id := uniqueID("hers")
		want = append(want, id)
		f.message(id, task, m.author, "WORDS of "+m.author, m.meta, i)
	}
	kept := map[string]string{}
	for i, m := range others {
		id := uniqueID("other")
		kept[id] = m.author
		f.message(id, task, m.author, "KEPT "+id, m.meta, 20+i)
	}
	if err := s.CreateSubject(ctx, datasubject.Subject{ID: subj, DisplayName: "Jane Doe"}); err != nil {
		t.Fatal(err)
	}
	ids := identifierValues{}
	for _, id := range [][2]string{{datasubject.KindUserID, jane}, {datasubject.KindChannel, "telegram:77" + n}, {datasubject.KindChannel, "slack:U" + n},
		{"username", "@rider" + n}, {"name", "Jane" + n}} {
		ids = append(ids, id[1])
		if err := s.AddIdentifier(ctx, subj, datasubject.Identifier{Kind: id[0], Value: id[1],
			Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(want)

	noAuthor, nameOnly, err := s.UnattributedMessages(ctx, subj)
	// The empty one and the unknown key; "rider" from a client, both Janes.
	if noAuthor, nameOnly = noAuthor-noAuthor0, nameOnly-nameOnly0; err != nil || noAuthor != 2 || nameOnly != 3 {
		t.Errorf("unattributed = %d, %d, %v", noAuthor, nameOnly, err)
	}

	c.want, c.kept, c.ids = want, kept, ids
	c.accessReport()
	c.recipients()
	c.erasure(c.besideALink(), n)
}

// found is the links that no one stored.
func (c *authored1456) found(exclusivity datasubject.Exclusivity) ([]datasubject.Link, error) {
	links, err := c.s.LinksWithAuthored(c.ctx, c.subj, exclusivity)
	return slices.DeleteFunc(links, func(l datasubject.Link) bool { return l.Source != datasubject.SourceMessageAuthor }), err
}

// accessReport: her words, whole.
func (c *authored1456) accessReport() {
	t, ctx, s, subj := c.t, c.ctx, c.s, c.subj
	links, err := c.found(datasubject.ExclusiveRow)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.rows(links); !slices.Equal(got, c.want) {
		t.Fatalf("messages of hers = %q, want %q", got, c.want)
	}
	items, err := s.CollectItems(ctx, subj, links)
	if err != nil {
		t.Fatal(err)
	}
	words := 0
	for _, it := range items {
		if it.Table != datasubject.TableTaskMessages {
			continue
		}
		words++
		if !strings.Contains(it.Content, "WORDS of ") || it.Exclusivity.TreatAsShared() || !it.ProvidedBySubject {
			t.Errorf("report item = %+v", it)
		}
	}
	if words != len(c.want) {
		t.Errorf("the report holds %d of %d messages", words, len(c.want))
	}
}

// recipients: who served the task's model calls received her words.
func (c *authored1456) recipients() {
	t, ctx, s, subj, task := c.t, c.ctx, c.s, c.subj, c.task
	c.exec(`INSERT INTO task_llm_usage (id, task_id, project_id, step_id, role, model, recipient, recorded_at) VALUES ($1, $2, $3, 's', 'r', 'm', 'prov', $4)`,
		uniqueID("use"), task, c.proj, c.at(1))
	calls, err := s.ReachCalls(ctx, subj)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(calls, func(c datasubject.ReachCall) bool { return c.Recipient == "prov" && c.Via == datasubject.ViaTask }) {
		t.Errorf("reached = %+v", calls)
	}
}

// besideALink: a message that a link names already keeps the treatment of that
// link. It returns every link, stored or found.
func (c *authored1456) besideALink() []datasubject.Link {
	t, ctx, s, subj := c.t, c.ctx, c.s, c.subj
	if err := s.AddLink(ctx, subj, datasubject.Link{Table: datasubject.TableTaskMessages, RowID: c.want[0], ProjectID: c.proj,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.SharedRow}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.ListLinks(ctx, subj)
	if err != nil {
		t.Fatal(err)
	}
	links, err := c.found(datasubject.SharedRow)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.rows(links); !slices.Equal(got, c.want[1:]) {
		t.Errorf("beside the link = %q, want %q", got, c.want[1:])
	}
	return append(stored, links...)
}

func (c *authored1456) erasure(links []datasubject.Link, n string) {
	t, ctx, s, subj := c.t, c.ctx, c.s, c.subj
	items, err := s.CollectItems(ctx, subj, links)
	if err != nil {
		t.Fatal(err)
	}
	items = slices.DeleteFunc(items, func(it datasubject.Item) bool { return it.Table != datasubject.TableTaskMessages })
	plan, err := datasubject.PlanErasure(datasubject.Request{ID: "r" + n, SubjectID: subj, Kind: datasubject.RequestErasure, State: datasubject.StateVerified,
		VerifiedAt: time.Now(), VerifiedBy: "op", ErasureGround: datasubject.GroundConsentWithdrawn}, items, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := &datasubject.Executor{Rows: s, Person: scopeOnly{s}, Artifacts: noFiles{},
		Redact: &datasubject.RedactDeps{Identifiers: c.ids, Transcripts: s, ApplyWithoutReview: true}}
	res, err := e.Execute(ctx, plan)
	if err != nil || !res.Complete() || len(res.Redacted) != len(c.want) {
		t.Fatalf("erasure: %v, %+v", err, res)
	}
	for _, id := range c.want {
		author, content := *c.str(`SELECT author_id FROM task_messages WHERE id = $1`, id), *c.str(`SELECT content FROM task_messages WHERE id = $1`, id)
		if author != "removed-participant-1" || !strings.HasPrefix(content, "[message removed at the request of a participant on ") {
			t.Errorf("her message = %q / %q", author, content)
		}
	}
	for id, author := range c.kept {
		got, content := c.str(`SELECT COALESCE(author_id, '') FROM task_messages WHERE id = $1`, id), c.str(`SELECT content FROM task_messages WHERE id = $1`, id)
		if *got != author || *content != "KEPT "+id {
			t.Errorf("a message of %q = %q / %q", author, *got, *content)
		}
	}
	if links, err = c.found(datasubject.SharedRow); err != nil || len(links) != 0 {
		t.Errorf("after the erasure: %+v, %v", links, err)
	}
}
