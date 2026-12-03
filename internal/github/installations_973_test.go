package github

// GitHub #973 (github-app-channel design, the 2026-12-01 multi-App
// amendment, item 5): the reconciler lists the App's installations and their
// repositories, so an installation event that was lost (2026-12-01: GitHub's
// ping and installation event were refused 401 after a re-registration) is
// caught up. An unbind may follow only a complete listing.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func stubAppAPI973(t *testing.T, failRepos bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(`[{"id":22,"account":{"login":"Org-B"}}]`))
				return
			}
			// A full first page: the lister must ask for page 2.
			ids := make([]string, 100)
			for i := range ids {
				ids[i] = fmt.Sprintf(`{"id":%d}`, 1000+i)
			}
			ids[0] = `{"id":11,"account":{"login":"me"}}`
			_, _ = w.Write([]byte("[" + strings.Join(ids, ",") + "]"))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"tok-` + id + `","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
			switch r.Header.Get("Authorization") {
			case "token tok-11":
				_, _ = w.Write([]byte(`{"total_count":2,"repositories":[{"full_name":"Acme/One"},{"full_name":"acme/two"}]}`))
			case "token tok-22":
				if failRepos {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				_, _ = w.Write([]byte(`{"total_count":1,"repositories":[{"full_name":"other/three"}]}`))
			default:
				_, _ = w.Write([]byte(`{"total_count":0,"repositories":[]}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestListAppInstallations973_ListsEveryPageAndRepository(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	srv := stubAppAPI973(t, false)
	defer srv.Close()
	got, err := ListAppInstallations(context.Background(), srv.Client(), srv.URL, 7, key)
	if err != nil {
		t.Fatal(err)
	}
	// #972: each installation's account is read with it; one listed with
	// none (here every id from 1000 on) has no entry.
	if got.Accounts[11] != "me" || got.Accounts[22] != "Org-B" {
		t.Fatalf("accounts = %v", got.Accounts)
	}
	if _, ok := got.Accounts[1000]; ok {
		t.Fatal("an installation listed with no account got one")
	}
	if !got.Complete {
		t.Fatalf("a listing with every call answered is not complete: %+v", got.Failed)
	}
	if len(got.Installations) != 101 {
		t.Fatalf("installations = %d, want 101 (100 on page 1, 1 on page 2)", len(got.Installations))
	}
	if r := got.Installations[11]; len(r) != 2 || r[0] != "Acme/One" {
		t.Fatalf("installation 11 repos = %v", r)
	}
	if r := got.Installations[22]; len(r) != 1 || r[0] != "other/three" {
		t.Fatalf("installation 22 repos = %v", r)
	}
}

func TestListAppInstallations973_AFailedInstallationIsNamedNotComplete(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	srv := stubAppAPI973(t, true)
	defer srv.Close()
	got, err := ListAppInstallations(context.Background(), srv.Client(), srv.URL, 7, key)
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete || !got.Failed[22] || got.Failed[11] {
		t.Fatalf("a failed repository listing must mark only its installation: complete=%v failed=%v", got.Complete, got.Failed)
	}
	if len(got.Installations[11]) != 2 {
		t.Fatal("the installations that listed must still be returned, for binding")
	}
}

func TestListAppInstallations973_TheAppListingFailingIsAnError(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer srv.Close()
	if _, err := ListAppInstallations(context.Background(), srv.Client(), srv.URL, 7, key); err == nil {
		t.Fatal("an App listing GitHub refused returned no error")
	}
}
