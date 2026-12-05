package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #673 slice 4b1: list prints the grants without secrets; revoke
// resolves the key from the list and posts the key's id with the client.
func TestCompanionOAuthCLI673_ListAndRevoke(t *testing.T) {
	var revokeBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/companion/oauth/grants":
			if r.URL.Query().Get("project") != "proj-a" {
				t.Errorf("project %q", r.URL.Query().Get("project"))
			}
			_, _ = io.WriteString(w, `{"grants":[{"client_id":"oac_1","client_name":"Claude","key_id":"akey_1","key_prefix":"sk-vornik-aa","key_label":"laptop"}]}`)
		case "/api/v1/companion/oauth/revoke":
			_ = json.NewDecoder(r.Body).Decode(&revokeBody)
			_, _ = io.WriteString(w, `{"revoked":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)

	var out bytes.Buffer
	companionOAuthListCmd.SetOut(&out)
	companionOAuthProject, companionOAuthKey, companionOAuthJSON = "proj-a", "", false
	if err := runCompanionOAuthList(companionOAuthListCmd, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "oac_1") || !strings.Contains(out.String(), "Claude") || !strings.Contains(out.String(), "sk-vornik-aa") {
		t.Fatalf("list output %q", out.String())
	}

	out.Reset()
	companionOAuthRevokeCmd.SetOut(&out)
	companionOAuthKey, companionOAuthClient = "sk-vornik-aa", "oac_1"
	if err := runCompanionOAuthRevoke(companionOAuthRevokeCmd, nil); err != nil {
		t.Fatal(err)
	}
	if revokeBody["key_id"] != "akey_1" || revokeBody["client_id"] != "oac_1" || revokeBody["project"] != "proj-a" {
		t.Fatalf("revoke body %v", revokeBody)
	}
	if !strings.Contains(out.String(), "Disconnected oac_1") {
		t.Fatalf("revoke output %q", out.String())
	}
	// An app not connected to the key is refused before any post.
	revokeBody = nil
	companionOAuthClient = "oac_unknown"
	if err := runCompanionOAuthRevoke(companionOAuthRevokeCmd, nil); err == nil || revokeBody != nil {
		t.Fatalf("an unknown app: err %v, posted %v", err, revokeBody)
	}
}
