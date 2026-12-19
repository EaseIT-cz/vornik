package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1180: the provider reads the FULL body (GetIssue clips at 16 KiB),
// writes the line first and the rest byte-identical, and writes nothing when
// the issue already has a line anywhere.
func TestPrependCustomerLine_1180(t *testing.T) {
	long := "Intro.\n\n" + strings.Repeat("x", 20<<10) + "\nend" // past the 16 KiB clip
	for name, tc := range map[string]struct {
		body    string
		wantErr error
	}{
		"no line, long body":       {body: long},
		"a line further down":      {body: "Intro\n\n**For the customer:** a person wrote this", wantErr: forge.ErrCustomerLinePresent},
		"the issue form's heading": {body: "### For the customer\n\nYou get X", wantErr: forge.ErrCustomerLinePresent},
	} {
		t.Run(name, func(t *testing.T) {
			var patched *string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/o/r/issues/7" {
					http.Error(w, "unexpected "+r.URL.Path, 400)
					return
				}
				switch r.Method {
				case http.MethodGet:
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "body": tc.body})
				case http.MethodPatch:
					var v map[string]string
					_ = json.NewDecoder(r.Body).Decode(&v)
					b := v["body"]
					patched = &b
					_, _ = w.Write([]byte(`{}`))
				default:
					http.Error(w, "unexpected "+r.Method, 400)
				}
			}))
			defer srv.Close()
			err := testProvider(srv.URL).PrependCustomerLine(context.Background(), "o/r", 7, "You get X.", "AI notice.")
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || patched != nil {
					t.Fatalf("err %v, patched %v: want %v and no write", err, patched != nil, tc.wantErr)
				}
				return
			}
			if err != nil || patched == nil {
				t.Fatalf("err %v, patched %v", err, patched != nil)
			}
			if want := "**For the customer:** You get X. _(AI notice.)_\n\n" + tc.body; *patched != want {
				t.Fatalf("written body differs: %d bytes, want %d; rest must be byte-identical", len(*patched), len(want))
			}
		})
	}
}

func TestPrependCustomerLine_RefusesABadLineBeforeTheNetwork_1180(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("no request expected, got %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	if err := testProvider(srv.URL).PrependCustomerLine(context.Background(), "o/r", 7, "see #12", "n"); err == nil {
		t.Fatal("a line with an issue reference must be refused")
	}
}
