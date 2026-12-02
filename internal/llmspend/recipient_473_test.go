package llmspend

// GitHub #473 (GDPR design §4.24): every usage row names its recipient, a
// cache hit names none, and a non-cache row without one is counted.

import (
	"context"
	"testing"
)

type recipientSink struct {
	countingSink
	missing map[string]int
}

func (s *recipientSink) MissingRecipient(source string) {
	if s.missing == nil {
		s.missing = map[string]int{}
	}
	s.missing[source]++
}

func TestRecord473_TheRowCarriesTheRecipient(t *testing.T) {
	repo, sink := &fakeRepo{}, &recipientSink{}
	r := New(repo, nil, "memory_titler", "memory_titler", WithFailureSink(sink))
	r.Record(context.Background(), Input{ProjectID: "p", Model: "m", PromptTokens: 1, Recipient: "bedrock:aws/eu-central-1"})
	r.Record(context.Background(), Input{ProjectID: "p", Model: "m", CacheHit: true})
	r.Record(context.Background(), Input{ProjectID: "p", Model: "m", PromptTokens: 1})
	if len(repo.rows) != 3 {
		t.Fatalf("%d rows", len(repo.rows))
	}
	if repo.rows[0].Recipient != "bedrock:aws/eu-central-1" {
		t.Errorf("row 0 recipient %q", repo.rows[0].Recipient)
	}
	if repo.rows[1].Recipient != "" || repo.rows[2].Recipient != "" {
		t.Errorf("rows 1-2 recipients %q %q, want empty", repo.rows[1].Recipient, repo.rows[2].Recipient)
	}
	if sink.missing["memory_titler"] != 1 {
		t.Errorf("missing-recipient count %v, want 1 (the non-cache row only)", sink.missing)
	}
}

func TestUpsert473_CountsAMissingRecipientToo(t *testing.T) {
	repo, sink := &fakeRepo{}, &recipientSink{}
	r := New(repo, nil, "workflow_step", "coder", WithFailureSink(sink))
	if err := r.Upsert(context.Background(), "u1", Input{ProjectID: "p", Model: "m", PromptTokens: 1}); err != nil {
		t.Fatal(err)
	}
	if sink.missing["workflow_step"] != 1 {
		t.Errorf("missing-recipient count %v, want 1", sink.missing)
	}
}

func TestRecord473_TheResolverNamesTheRecipientAndAnExplicitOneWins(t *testing.T) {
	repo, sink := &fakeRepo{}, &recipientSink{}
	r := New(repo, nil, "memory_classifier", "classifier", WithFailureSink(sink),
		WithRecipients(func(model string) string { return "route-of-" + model }))
	r.Record(context.Background(), Input{ProjectID: "p", Model: "m1", PromptTokens: 1})
	r.Record(context.Background(), Input{ProjectID: "p", Model: "emb", PromptTokens: 1, Recipient: "http:embed.example.net"})
	r.Record(context.Background(), Input{ProjectID: "p", Model: "m1", CacheHit: true})
	got := []string{repo.rows[0].Recipient, repo.rows[1].Recipient, repo.rows[2].Recipient}
	if got[0] != "route-of-m1" || got[1] != "http:embed.example.net" || got[2] != "" {
		t.Errorf("recipients %q", got)
	}
	if len(sink.missing) != 0 {
		t.Errorf("nothing is missing here: %v", sink.missing)
	}
}
