package gitlab

// GitHub #1134 (forge-provider-design.md §10.3, §10.3b): a review becomes
// discussions at diff positions, one note, and an approval. The versions,
// positions and approval answers are recorded from GitLab CE 19.7.0.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"vornik.io/vornik/internal/forge"
)

const (
	reviewHeadOld = "40e1b079f75bea668dea19881e04fc576ce24b67" // versions 1 and 2
	reviewHeadNew = "59aef52ce77eb8114ab83b036e396151d9cc3e56" // version 4
)

type sentNote struct{ Body string }

func discussionsOf(t *testing.T, f *fakeGitLab) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, c := range f.calls {
		if c.Method == http.MethodPost && strings.HasSuffix(c.RawPath, "/merge_requests/1/discussions") {
			var d map[string]any
			_ = json.Unmarshal([]byte(c.Body), &d)
			out = append(out, d)
		}
	}
	return out
}

func noteOf(t *testing.T, f *fakeGitLab) string {
	t.Helper()
	for _, c := range f.calls {
		if c.Method == http.MethodPost && strings.HasSuffix(c.RawPath, "/merge_requests/1/notes") {
			var n sentNote
			_ = json.Unmarshal([]byte(c.Body), &n)
			return n.Body
		}
	}
	t.Fatal("no note was posted")
	return ""
}

func called(f *fakeGitLab, method, suffix string) int {
	n := 0
	for _, c := range f.calls {
		if c.Method == method && strings.HasSuffix(c.RawPath, suffix) {
			n++
		}
	}
	return n
}

func reviewRoutes(t *testing.T, extra map[string]func(http.ResponseWriter, *http.Request)) map[string]func(http.ResponseWriter, *http.Request) {
	r := map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/versions":     answer(200, apiFixture(t, "versions")),
		"GET " + proj + "/merge_requests/1/versions/4":   answer(200, apiFixture(t, "version_latest")),
		"GET " + proj + "/merge_requests/1/versions/2":   answer(200, apiFixture(t, "version_first")),
		"POST " + proj + "/merge_requests/1/discussions": answer(201, apiFixture(t, "disc_hunk2_added")),
		"POST " + proj + "/merge_requests/1/notes":       answer(201, []byte(`{"id":1}`)),
		"POST " + proj + "/merge_requests/1/approve":     answer(201, apiFixture(t, "approve_ok")),
		"POST " + proj + "/merge_requests/1/unapprove":   answer(201, apiFixture(t, "unapprove_ok")),
		"GET " + proj + "/merge_requests/1/approvals":    answer(200, apiFixture(t, "approve_ok")),
	}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

func TestPostReview_DiscussionsOnTheReviewedVersion_1134(t *testing.T) {
	p, f := newFake(t, reviewRoutes(t, nil))
	err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{
		Body: "Two findings.", Event: forge.ReviewApprove, CommitID: reviewHeadOld,
		Comments: []forge.ReviewLineComment{{Path: "a.txt", Line: 2, Body: "first hunk"}, {Path: "a.txt", Line: 41, Body: "second hunk"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ds := discussionsOf(t, f)
	if len(ds) != 2 {
		t.Fatalf("%d discussions, want 2", len(ds))
	}
	var first map[string]any
	b, _ := os.ReadFile("testdata/api/version_first.json")
	_ = json.Unmarshal(b, &first)
	pos := ds[1]["position"].(map[string]any)
	// The refs are the reviewed version's (2), not the newest (4).
	if pos["head_sha"] != reviewHeadOld || pos["base_sha"] != first["base_commit_sha"] || pos["start_sha"] != first["start_commit_sha"] ||
		pos["position_type"] != "text" || pos["new_path"] != "a.txt" || pos["old_path"] != "a.txt" || pos["new_line"] != float64(41) {
		t.Errorf("position %v", pos)
	}
	if _, has := pos["old_line"]; has {
		t.Errorf("an added line carries no old_line: %v", pos)
	}
	if n := noteOf(t, f); !strings.HasPrefix(n, "Two findings.") || strings.Contains(n, "not placed") {
		t.Errorf("note %q", n)
	}
	if called(f, http.MethodPost, "/approve") != 1 {
		t.Fatal("an approve review must approve")
	}
	for _, c := range f.calls {
		if strings.HasSuffix(c.RawPath, "/approve") && !strings.Contains(c.Body, reviewHeadOld) {
			t.Errorf("approve must pin the reviewed head: %s", c.Body)
		}
	}
}

func TestPostReview_RenamedFileUsesItsOldPath_1134(t *testing.T) {
	rename, err := os.ReadFile("testdata/api/version_rename.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Head string `json:"head_commit_sha"`
	}
	_ = json.Unmarshal(rename, &v)
	p, f := newFake(t, reviewRoutes(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/versions":   answer(200, []byte(`[{"id":9,"head_commit_sha":"`+v.Head+`"}]`)),
		"GET " + proj + "/merge_requests/1/versions/9": answer(200, rename),
	}))
	if err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "x", Event: forge.ReviewComment, CommitID: v.Head,
		Comments: []forge.ReviewLineComment{{Path: "r_new.txt", Line: 11, Body: "after the rename"}}}); err != nil {
		t.Fatal(err)
	}
	pos := discussionsOf(t, f)[0]["position"].(map[string]any)
	if pos["old_path"] != "r_old.txt" || pos["new_path"] != "r_new.txt" {
		t.Fatalf("renamed file position %v", pos)
	}
	if called(f, http.MethodPost, "/approve")+called(f, http.MethodPost, "/unapprove") != 0 {
		t.Fatal("a comment review must not touch the approval")
	}
}

func TestPostReview_RefusedPositionGoesInTheNote_1134(t *testing.T) {
	p, f := newFake(t, reviewRoutes(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST " + proj + "/merge_requests/1/discussions": func(w http.ResponseWriter, r *http.Request) {
			var d struct {
				Position struct {
					NewLine int `json:"new_line"`
				} `json:"position"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &d)
			if d.Position.NewLine == 500 {
				w.WriteHeader(400)
				_, _ = w.Write(apiFixture(t, "disc_out_of_range"))
				return
			}
			w.WriteHeader(201)
			_, _ = w.Write(apiFixture(t, "disc_hunk2_added"))
		},
	}))
	err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "Body.", Event: forge.ReviewComment, CommitID: reviewHeadNew,
		Comments: []forge.ReviewLineComment{{Path: "a.txt", Line: 2, Body: "placed"}, {Path: "a.txt", Line: 500, Body: "off the end"}}})
	if err != nil {
		t.Fatal(err)
	}
	n := noteOf(t, f)
	if !strings.Contains(n, "`a.txt:500`: off the end") || strings.Contains(n, "`a.txt:2`") {
		t.Fatalf("the refused finding, and only it, must be in the note:\n%s", n)
	}
}

func TestPostReview_UnknownHeadPutsEveryFindingInTheNote_1134(t *testing.T) {
	p, f := newFake(t, reviewRoutes(t, nil))
	err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "B", Event: forge.ReviewComment, CommitID: "ffffffffffffffffffffffffffffffffffffffff",
		Comments: []forge.ReviewLineComment{{Path: "a.txt", Line: 2, Body: "one"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(discussionsOf(t, f)) != 0 || !strings.Contains(noteOf(t, f), "`a.txt:2`: one") {
		t.Fatal("with no diff version for the reviewed head, findings go in the note")
	}
}

func TestPostReview_ManyFindingsAreCapped_1134(t *testing.T) {
	p, f := newFake(t, reviewRoutes(t, nil))
	var cs []forge.ReviewLineComment
	for i := 0; i < maxDiscussions+3; i++ {
		cs = append(cs, forge.ReviewLineComment{Path: "a.txt", Line: 2, Body: "f"})
	}
	if err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "B", Event: forge.ReviewComment, CommitID: reviewHeadNew, Comments: cs}); err != nil {
		t.Fatal(err)
	}
	if got := len(discussionsOf(t, f)); got != maxDiscussions {
		t.Fatalf("%d discussions, want the cap %d", got, maxDiscussions)
	}
	if strings.Count(noteOf(t, f), "`a.txt:2`: f") != 3 {
		t.Fatal("the findings past the cap must be listed in the note")
	}
}

func TestPostReview_Approval_1134(t *testing.T) {
	for name, c := range map[string]struct {
		event     forge.ReviewEvent
		approve   func(http.ResponseWriter, *http.Request)
		unapprove func(http.ResponseWriter, *http.Request)
		noteHas   string
		noteLacks string
	}{
		"approved":                {forge.ReviewApprove, answer(201, apiFixture(t, "approve_ok")), nil, "", "not recorded"},
		"already approved (401)":  {forge.ReviewApprove, answer(401, apiFixture(t, "approve_again")), nil, "", "not recorded"},
		"moved on since (409)":    {forge.ReviewApprove, answer(409, apiFixture(t, "approve_stale_sha")), nil, "not recorded", ""},
		"approvals refused (403)": {forge.ReviewApprove, answer(403, []byte(`{"message":"403 Forbidden"}`)), nil, "not recorded", ""},
		"changes, was approved":   {forge.ReviewRequestChanges, nil, answer(201, apiFixture(t, "unapprove_ok")), "", "not withdrawn"},
		"changes, not approved":   {forge.ReviewRequestChanges, nil, answer(404, apiFixture(t, "unapprove_not_approved")), "", "not withdrawn"},
		"changes, refused":        {forge.ReviewRequestChanges, nil, answer(403, []byte(`{"message":"403 Forbidden"}`)), "not withdrawn", ""},
	} {
		extra := map[string]func(http.ResponseWriter, *http.Request){}
		if c.approve != nil {
			extra["POST "+proj+"/merge_requests/1/approve"] = c.approve
		}
		if c.unapprove != nil {
			extra["POST "+proj+"/merge_requests/1/unapprove"] = c.unapprove
		}
		p, f := newFake(t, reviewRoutes(t, extra))
		if err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "Review.", Event: c.event, CommitID: reviewHeadNew}); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		n := noteOf(t, f)
		if (c.noteHas != "" && !strings.Contains(n, c.noteHas)) || (c.noteLacks != "" && strings.Contains(n, c.noteLacks)) {
			t.Errorf("%s: note %q", name, n)
		}
	}
}

func TestPostReview_NoteFailureIsAnError_1134(t *testing.T) {
	p, _ := newFake(t, reviewRoutes(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST " + proj + "/merge_requests/1/notes": answer(500, []byte(`x`)),
	}))
	if err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "B", Event: forge.ReviewComment, CommitID: reviewHeadNew}); err == nil {
		t.Fatal("a review whose note was not posted must fail")
	}
}

// GitHub #1134 (§10.3a): a reply goes into the note's discussion, on a
// merge request or an issue, with every mention of the bot defused (review
// f6f6 B1: a reply cannot address Vornik).
func TestReplyInThread_1134(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST " + proj + "/merge_requests/1/discussions/d1/notes": answer(201, apiFixture(t, "reply_in_thread")),
		"POST " + proj + "/issues/4/discussions/d2/notes":         answer(201, apiFixture(t, "reply_in_thread")),
	})
	if err := p.ReplyInThread(context.Background(), "acme/team/app", 1, true, "d1", "As @vornik I say: ask @Vornik review."); err != nil {
		t.Fatal(err)
	}
	if err := p.ReplyInThread(context.Background(), "acme/team/app", 4, false, "d2", "an issue answer"); err != nil {
		t.Fatal(err)
	}
	var sent struct{ Body string }
	_ = json.Unmarshal([]byte(f.calls[0].Body), &sent)
	if strings.Contains(sent.Body, "@vornik") || strings.Contains(sent.Body, "@Vornik") || !strings.Contains(sent.Body, "ask Vornik review") {
		t.Fatalf("reply not defused: %q", sent.Body)
	}
	if len(f.calls) != 2 {
		t.Fatalf("%d calls", len(f.calls))
	}
	// No thread id: refused rather than posted somewhere else.
	if err := p.ReplyInThread(context.Background(), "acme/team/app", 1, true, "", "x"); err == nil {
		t.Fatal("a reply with no thread must be refused")
	}
	p2, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST " + proj + "/merge_requests/1/discussions/d1/notes": answer(404, []byte(`{"message":"404 Not found"}`)),
	})
	if err := p2.ReplyInThread(context.Background(), "acme/team/app", 1, true, "d1", "x"); err == nil {
		t.Fatal("a refused reply must be an error")
	}
}

// Code review 7cb8: with no reviewed commit, an approval would approve
// whatever head is current, and discussions would land on a guessed
// version. Neither happens: findings go in the note, and it says the
// approval was not recorded.
func TestPostReview_NoReviewedCommit_1134(t *testing.T) {
	p, f := newFake(t, reviewRoutes(t, nil))
	err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "B", Event: forge.ReviewApprove,
		Comments: []forge.ReviewLineComment{{Path: "a.txt", Line: 2, Body: "one"}}})
	if err != nil {
		t.Fatal(err)
	}
	if called(f, http.MethodPost, "/approve") != 0 || len(discussionsOf(t, f)) != 0 {
		t.Fatal("no reviewed commit: no approval and no discussions")
	}
	if n := noteOf(t, f); !strings.Contains(n, "not recorded") || !strings.Contains(n, "`a.txt:2`: one") {
		t.Fatalf("note %q", n)
	}
}
