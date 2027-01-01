package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

func keyCall1541(t *testing.T, h func(http.ResponseWriter, *http.Request), method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, newAuthOffRequest(method, path, strings.NewReader(body)))
	return rec
}

// GitHub #1541: the console recorded who made, rotated or changed a key; the
// same action with vornikctl left no record.
func TestKeys1541_EveryRESTChangeLeavesAnAuditRow(t *testing.T) {
	repo, audit := &memAPIKeyRepo{}, &stubAdminAuditRepo{}
	s := newAPIKeyServer(repo)
	s.adminAuditRepo = audit
	base := "/api/v1/projects/assistant/keys"

	rec := keyCall1541(t, s.CreateAPIKey, http.MethodPost, base, `{"name":"ci"}`)
	var made createAPIKeyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &made); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	id := made.ID
	with := func(h func(http.ResponseWriter, *http.Request, string)) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) { h(w, r, id) }
	}
	keyCall1541(t, with(s.UpdateAllowPushHandler), http.MethodPut, base+"/"+id+"/allow-push", `{"allow_push":true}`)
	keyCall1541(t, with(s.UpdateAPIKeyAllowedWorkflows), http.MethodPut, base+"/"+id+"/workflows", `{"allowed_workflows":["a"]}`)
	keyCall1541(t, with(s.RotateAPIKey), http.MethodPost, base+"/"+id+"/rotate", "")

	var actions []string
	for _, row := range audit.rows {
		actions = append(actions, row.Action)
		if row.Target != id || row.Source != "api" {
			t.Errorf("%s: target %q source %q", row.Action, row.Target, row.Source)
		}
		if strings.Contains(row.After, made.Secret) || strings.Contains(row.After, made.KeyPrefix) {
			t.Errorf("%s: the row holds the key: %s", row.Action, row.After)
		}
	}
	for _, want := range []string{"key.create", "key.push.enable", "key.workflows", "credential.revoke", "key.rotate"} {
		if !slices.Contains(actions, want) {
			t.Errorf("no %s row; rows: %v", want, actions)
		}
	}
}

type revokeFails1541 struct{ *memAPIKeyRepo }

func (revokeFails1541) Revoke(context.Context, string) error { return errors.New("database is locked") }

func TestKeys1541_RotateSaysTheOldKeyIsLive(t *testing.T) {
	repo := revokeFails1541{&memAPIKeyRepo{}}
	_ = repo.Create(context.Background(), &persistence.APIKey{ID: "akey-old", ProjectID: "assistant", Name: "ci"})
	s := newAPIKeyServer(repo)
	rec := keyCall1541(t, func(w http.ResponseWriter, r *http.Request) { s.RotateAPIKey(w, r, "akey-old") },
		http.MethodPost, "/api/v1/projects/assistant/keys/akey-old/rotate", "")
	var got createAPIKeyResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusCreated || !strings.Contains(got.Warning, "akey-old is still live") {
		t.Errorf("%d %q", rec.Code, got.Warning)
	}
}

func TestKeys1541_AnExpiredKeyIsNotRotated(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	repo := &memAPIKeyRepo{}
	_ = repo.Create(context.Background(), &persistence.APIKey{ID: "akey-old", ProjectID: "assistant", Name: "ci", ExpiresAt: &past})
	s := newAPIKeyServer(repo)
	rec := keyCall1541(t, func(w http.ResponseWriter, r *http.Request) { s.RotateAPIKey(w, r, "akey-old") },
		http.MethodPost, "/api/v1/projects/assistant/keys/akey-old/rotate", "")
	if rec.Code != http.StatusConflict || len(repo.rows) != 1 {
		t.Errorf("%d with %d keys: %s", rec.Code, len(repo.rows), rec.Body)
	}
}
