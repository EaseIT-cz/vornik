package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #1433: Vornik's own keys are secrets for the scans, and creating one
// must still hand it to its user whole. `vornikctl key create` prints this
// answer.
func TestCreateAPIKey_HandsTheKeyOverWhole_1433(t *testing.T) {
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := &memAPIKeyRepo{}
	s := newAPIKeyServer(repo)
	s.secretsDetector = det
	rec := httptest.NewRecorder()
	s.CreateAPIKey(rec, newAuthOffRequest(http.MethodPost, "/api/v1/projects/assistant/keys", strings.NewReader(`{"name":"ha-key"}`)))
	var got createAPIKeyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(repo.rows) != 1 || apikey.Hash(got.Secret) != repo.rows[0].KeyHash {
		t.Fatal("the answer does not hold the key that was stored")
	}
	if fs := secrets.DropHeuristic(det.Scan([]byte(got.Secret))); len(fs) != 1 || fs[0].Match != got.Secret {
		t.Fatal("the scans do not know the key")
	}
	if fs := det.Scan([]byte("the key " + got.KeyPrefix + " in the list")); len(fs) != 0 {
		t.Fatal("the scans take the display prefix for a key")
	}
}
