package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/forge"
)

func TestHeadSHA1161(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls/12" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"number":12,"head":{"ref":"feat","sha":"abc123"}}`)
	}))
	defer srv.Close()
	var r forge.HeadReader = testProvider(srv.URL)
	if got, err := r.HeadSHA(context.Background(), "o/r", 12); err != nil || got != "abc123" {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := r.HeadSHA(context.Background(), "o/r", 13); err == nil {
		t.Error("a pull request that is not there must be an error")
	}
}
