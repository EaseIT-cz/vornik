package gitlab

// GitHub #1134 (forge-provider-design.md §10.1.2, the outcome table):
// trusted is member access level 30 or more; bot is the user's bot field or
// the project-token username; a 404 from members is "not a member", no
// error; any other failure fails closed with an error.

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"vornik.io/vornik/internal/forge"
)

func TestCheckAuthor_1134(t *testing.T) {
	member := func(level string) func(http.ResponseWriter, *http.Request) {
		return answer(200, []byte(`{"id":42,"username":"x","access_level":`+level+`}`))
	}
	for name, c := range map[string]struct {
		routes            map[string]func(http.ResponseWriter, *http.Request)
		trusted, bot, err bool
		calls             int
	}{
		"a developer, a person": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": member("30"),
			"GET /api/v4/users/42":            answer(200, apiFixture(t, "user_root")),
		}, true, false, false, 3},
		"the project token's bot": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": answer(200, apiFixture(t, "member_bot")),
			"GET /api/v4/users/42":            answer(200, apiFixture(t, "user_bot")),
		}, true, true, false, 3},
		"a bot by name only": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": member("40"),
			"GET /api/v4/users/42":            answer(200, []byte(`{"id":42,"username":"group_7_bot_abc","bot":false}`)),
		}, true, true, false, 3},
		"a reporter": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": member("20"),
		}, false, false, false, 2},
		"not a member": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": answer(404, apiFixture(t, "member_missing")),
		}, false, false, false, 2},
		"members failed": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": answer(502, []byte(`bad gateway`)),
		}, false, false, true, 2},
		"refused": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": answer(401, []byte(`{"message":"401 Unauthorized"}`)),
		}, false, false, true, 2},
		"users failed": {map[string]func(http.ResponseWriter, *http.Request){
			"GET " + proj + "/members/all/42": member("30"),
			"GET /api/v4/users/42":            answer(500, []byte(`x`)),
		}, false, false, true, 3},
	} {
		c.routes["GET /api/v4/user"] = answer(200, []byte(`{"id":99,"username":"vornik-token-user"}`))
		p, f := newFake(t, c.routes)
		p.tokenEnv = "GITLAB_TOKEN_AUTHOR_" + name // its own pacing gate
		trusted, bot, err := p.CheckAuthor(context.Background(), "acme/team/app", 42)
		if trusted != c.trusted || bot != c.bot || (err != nil) != c.err || len(f.calls) != c.calls {
			t.Errorf("%s: trusted %v bot %v err %v calls %d; want %v %v err=%v calls %d",
				name, trusted, bot, err, len(f.calls), c.trusted, c.bot, c.err, c.calls)
		}
	}
}

func TestClassifyEvent_CarriesAuthorID_1134(t *testing.T) {
	job, ok := testProvider(t).ClassifyEvent(http.Header{}, loadHook(t, "note_mr"))
	if !ok || job.AuthorID != 1 {
		t.Fatalf("note command: ok %v author id %d, want 1", ok, job.AuthorID)
	}
}

// Review f6f6 B1: Vornik posts as the token's user. A note by that user is
// a bot's, whatever its name, so the relay's bot gate drops it and a reply
// cannot start another (a personal token's user has no bot name).
func TestCheckAuthor_TheTokensOwnUserIsABot_1134(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api/v4/user": answer(200, []byte(`{"id":7,"username":"alice","bot":false}`)),
	})
	p.tokenEnv = "GITLAB_TOKEN_SELF"
	trusted, bot, err := p.CheckAuthor(context.Background(), "acme/team/app", 7)
	if err != nil || !bot || trusted {
		t.Fatalf("own user: trusted %v bot %v err %v, want a bot", trusted, bot, err)
	}
	// Cached: a second check costs no /user call.
	_, _, _ = p.CheckAuthor(context.Background(), "acme/team/app", 7)
	if n := called(f, http.MethodGet, "/api/v4/user"); n != 1 {
		t.Fatalf("GET /user called %d times, want 1 (cached)", n)
	}
}

func withNote(t *testing.T, hook, text string) []byte {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(loadHook(t, hook), &body); err != nil {
		t.Fatal(err)
	}
	body["object_attributes"].(map[string]any)["note"] = text
	b, _ := json.Marshal(body)
	return b
}

// GitHub #1134 (§10.3a): a note that mentions the bot but names no command
// is a reply job, on a merge request or an issue, carrying its thread.
func TestClassifyEvent_Mention_1134(t *testing.T) {
	p := testProvider(t)
	job, ok := p.ClassifyEvent(http.Header{}, withNote(t, "note_mr", "@vornik what does this change?"))
	want := forge.ForgeJob{Provider: "gitlab", Repo: "acme/team/app", Action: forge.ActionMention, Command: forge.CommandReply,
		Number: 1, DefaultBranch: "main", IsChangeRequest: true, OnDemand: true, Title: "Add feature",
		HeadRef: "refs/merge-requests/1/head", HeadSHA: headSecond,
		CommentBody: "@vornik what does this change?", CommentAuthor: "root", AuthorID: 1,
		ThreadID: "06986b72325198d8bb1137ad160afa7537de8258"}
	if !ok || !reflect.DeepEqual(job, want) {
		t.Fatalf("merge request mention:\n got %+v (ok %v)\nwant %+v", job, ok, want)
	}
	job, ok = p.ClassifyEvent(http.Header{}, withNote(t, "note_issue", "@vornik is this a duplicate?"))
	if !ok || !job.IsReply() || job.IsChangeRequest || job.Number != 1 || job.Title != "Bug in a" ||
		job.ThreadID != "a9021fd3233469a2ccdda9e4271b89587af30b1a" || job.HeadRef != "" {
		t.Fatalf("issue mention: %+v (ok %v)", job, ok)
	}
	// A command stays a command; a note without the handle is nothing.
	if job, _ := p.ClassifyEvent(http.Header{}, withNote(t, "note_mr", "@vornik review")); job.IsReply() {
		t.Fatal("a command classified as a reply")
	}
	if _, ok := p.ClassifyEvent(http.Header{}, withNote(t, "note_issue", "just a comment")); ok {
		t.Fatal("a note without the handle must be ignored")
	}
	// The project bot's own note is marked a bot even when it mentions us.
	if job, ok := p.ClassifyEvent(http.Header{}, withNote(t, "note_mr_by_project_bot", "@vornik thanks")); !ok || !job.AuthorIsBot {
		t.Fatalf("bot mention: %+v", job)
	}
}
