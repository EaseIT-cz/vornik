package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1586: the branch name went into the list address as it was, so
// everything after "&" or "#" was lost and an open request was not found.
func TestOpenChangeRequest_1586_TheBranchNameIsEscaped(t *testing.T) {
	var head string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			head = r.URL.Query().Get("head")
			_, _ = w.Write([]byte(`[{"html_url":"https://x/pr/1","number":1,"state":"open"}]`))
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
	}))
	defer srv.Close()
	if _, err := testProvider(srv.URL).OpenChangeRequest(context.Background(),
		forge.ChangeRequestSpec{Repo: "o/r", Head: "fix/a&b#1", Base: "main", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	if head != "o:fix/a&b#1" {
		t.Errorf("GitHub was asked for %q", head)
	}
}
