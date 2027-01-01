package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1137: GitLab obeys a line such as /merge in a description or comment
// with the rights of Vornik's token, and the text can be a model's or a
// stranger's.
func TestPublish_NoQuickAction1137(t *testing.T) {
	p := testProvider(t)
	for in, want := range map[string]string{
		"/merge":                        `\/merge`,
		"Done.\n/ready\n/approve now":   "Done.\n" + `\/ready` + "\n" + `\/approve now`,
		"a\r\n  /close\r\n\t/label ~x":  "a\n  " + `\/close` + "\n\t" + `\/label ~x`,
		"a\r/merge":                     "a\n" + `\/merge`,
		"```\nx\n```\n/merge":           "```\nx\n```\n" + `\/merge`,
		"/usr/bin/env and a /merge b":   "/usr/bin/env and a /merge b",
		"see https://x.example/y /z\n/": "see https://x.example/y /z\n/",
	} {
		require.Equal(t, p.WithMark(context.Background(), want, forge.ProviderGitLab), p.publish(context.Background(), in), "%q", in)
	}
}

// Every way the provider posts a text goes through it.
func TestPosts_NoQuickAction1137(t *testing.T) {
	created := answer(201, []byte(`{"iid":2,"web_url":"https://gitlab.example.org/x/-/merge_requests/2"}`))
	mr := proj + "/merge_requests"
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + mr:               answer(200, []byte(`[]`)),
		"POST " + mr:              created,
		"POST " + mr + "/2/notes": created,
		"POST " + mr + "/2/discussions/abc/notes": created,
	})
	ctx, repo, text := context.Background(), "acme/team/app", "Done.\n/merge"
	_, err := p.OpenChangeRequest(ctx, forge.ChangeRequestSpec{Repo: repo, Head: "h", Base: "main", Title: "T", Body: text, Draft: true})
	require.NoError(t, err)
	require.NoError(t, p.PostComment(ctx, repo, 2, text))
	require.NoError(t, p.ReplyInThread(ctx, repo, 2, true, "abc", text))
	posts := 0
	for _, c := range f.calls {
		if c.Method != http.MethodPost {
			continue
		}
		posts++
		var sent struct{ Body, Description string }
		require.NoError(t, json.Unmarshal([]byte(c.Body), &sent))
		require.Contains(t, sent.Body+sent.Description, `\/merge`, c.RawPath)
		for _, line := range strings.Split(sent.Body+sent.Description, "\n") {
			require.False(t, strings.HasPrefix(strings.TrimSpace(line), "/"), "%s posts the line %q", c.RawPath, line)
		}
	}
	require.Equal(t, 3, posts)
}
