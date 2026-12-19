package forge

// GitHub #1134 (forge-provider-design.md §10.3a): forge.post_reply posts
// the reply workflow's answer in the mention's thread, through the same
// publication checkpoint as a review (secret scan, #838) and with the AI
// disclosure (Art 50(1)); review f6f6 B3.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/secrets"
)

type replyProvider struct {
	*fakeProvider
	repo, thread, body string
	number             int
	isCR               bool
	calls              int
}

func (p *replyProvider) ReplyInThread(_ context.Context, repo string, number int, isCR bool, thread, body string) error {
	p.calls++
	p.repo, p.number, p.isCR, p.thread, p.body = repo, number, isCR, thread, body
	return nil
}

func replyJob() forgeapi.ForgeJob {
	return forgeapi.ForgeJob{Provider: "gitlab", Repo: "acme/team/app", Number: 3, IsChangeRequest: true,
		Action: forgeapi.ActionMention, Command: forgeapi.CommandReply, ThreadID: "d1", OnDemand: true}
}

func newTestPostReplyHandler(r ProviderResolver, d Discloser) *PostReplyHandler {
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		panic(err)
	}
	return NewPostReplyHandler(r, d).WithSecretsDetector(det)
}

func TestPostReply_PostsInTheThread_1134(t *testing.T) {
	prov := &replyProvider{fakeProvider: &fakeProvider{}}
	h := newTestPostReplyHandler(fakeResolver{p: prov}, realDiscloser())
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	out, err := h.Execute(context.Background(), executor.SystemStepInput{
		Task:       taskWithJob(replyJob()),
		PrevResult: json.RawMessage(`{"message":"It adds b.txt. Token: ` + secret + `"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if prov.calls != 1 || prov.thread != "d1" || prov.number != 3 || !prov.isCR || prov.repo != "acme/team/app" {
		t.Fatalf("reply went to %+v", prov)
	}
	if !strings.HasPrefix(prov.body, "It adds b.txt.") || !strings.Contains(prov.body, noticeText()) {
		t.Errorf("reply body %q", prov.body)
	}
	if strings.Contains(prov.body, secret) {
		t.Fatal("a secret in the answer reached the forge")
	}
	if !strings.Contains(string(out.Result), `"posted":true`) {
		t.Errorf("result %s", out.Result)
	}
}

func TestPostReply_Refusals_1134(t *testing.T) {
	notReply := replyJob()
	notReply.Command, notReply.Action = "review", "comment_command"
	for name, c := range map[string]struct {
		prov forgeapi.ForgeProvider
		disc Discloser
		job  forgeapi.ForgeJob
		prev string
	}{
		"no discloser":               {&replyProvider{fakeProvider: &fakeProvider{}}, nil, replyJob(), `{"message":"x"}`},
		"not a reply job":            {&replyProvider{fakeProvider: &fakeProvider{}}, realDiscloser(), notReply, `{"message":"x"}`},
		"a provider without threads": {&fakeProvider{}, realDiscloser(), replyJob(), `{"message":"x"}`},
		"an empty answer":            {&replyProvider{fakeProvider: &fakeProvider{}}, realDiscloser(), replyJob(), `{"message":"  "}`},
	} {
		h := newTestPostReplyHandler(fakeResolver{p: c.prov}, c.disc)
		_, err := h.Execute(context.Background(), executor.SystemStepInput{Task: taskWithJob(c.job), PrevResult: json.RawMessage(c.prev)})
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
		if rp, ok := c.prov.(*replyProvider); ok && rp.calls != 0 {
			t.Errorf("%s: posted anyway", name)
		}
	}
}
