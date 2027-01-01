package api

// GitHub #1172 (found at production: swarms.vornik.io, 2026-12-18): the
// ChatGPT connector was refused with "only public clients may sign in".
// ChatGPT's metadata document now declares private_key_jwt as its method,
// with ["none", "private_key_jwt"] supported; this server offers only
// "none", so the shared method is "none" and ChatGPT signs in as a public
// client with PKCE (LLD 25, CIMD step 4, amended).

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

// chatGPTDoc is ChatGPT's recorded document with its client_id and redirect
// pointed at the test server; the auth-method fields are as recorded.
func chatGPTDoc(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/chatgpt_client_metadata_2026-12-18.json")
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func serveDoc(c *cimdServer, d map[string]any) {
	c.doc.Store(func(id string) (int, string) {
		d["client_id"] = id
		d["redirect_uris"] = []string{cb673}
		b, _ := json.Marshal(d)
		return http.StatusOK, string(b)
	})
}

func TestCIMD_ChatGPTsRecordedDocumentIsAccepted_1172(t *testing.T) {
	e := newOAuthEnv673(t)
	c := newCIMDServer(t, e)
	d := chatGPTDoc(t)
	if d["token_endpoint_auth_method"] != "private_key_jwt" {
		t.Fatalf("the fixture must be ChatGPT's private_key_jwt document, got %v", d["token_endpoint_auth_method"])
	}
	serveDoc(c, d)
	name, redirects, err := e.s.fetchCIMD(context.Background(), c.id())
	if err != nil || name != "ChatGPT" || len(redirects) != 1 {
		t.Fatalf("ChatGPT's document: %q %v %v", name, redirects, err)
	}
}

// GitHub #1175 F-F6: the rule is the shared method, not ChatGPT's own choice.
// A document that prefers a client secret and supports none is accepted, by
// design: this server never takes a secret, so the client signs in as public.
func TestCIMD_ASecretPreferredWithNoneSupportedIsAccepted_1175(t *testing.T) {
	e := newOAuthEnv673(t)
	c := newCIMDServer(t, e)
	d := chatGPTDoc(t)
	d["token_endpoint_auth_method"] = "client_secret_basic"
	d["token_endpoint_auth_methods_supported"] = []string{"client_secret_basic", "none"}
	serveDoc(c, d)
	if _, redirects, err := e.s.fetchCIMD(context.Background(), c.id()); err != nil || len(redirects) != 1 {
		t.Fatalf("a client that supports none signs in as a public client: %v %v", redirects, err)
	}
}

func TestCIMD_OnlyConfidentialMethodsAreStillRefused_1172(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"private_key_jwt only": func(d map[string]any) { d["token_endpoint_auth_methods_supported"] = []string{"private_key_jwt"} },
		"no supported list":    func(d map[string]any) { delete(d, "token_endpoint_auth_methods_supported") },
		"a secret, none not offered": func(d map[string]any) {
			d["token_endpoint_auth_method"] = "client_secret_basic"
			d["token_endpoint_auth_methods_supported"] = []string{"client_secret_basic", "client_secret_post"}
		},
	} {
		e := newOAuthEnv673(t)
		c := newCIMDServer(t, e)
		d := chatGPTDoc(t)
		edit(d)
		serveDoc(c, d)
		if _, _, err := e.s.fetchCIMD(context.Background(), c.id()); err == nil || !strings.Contains(err.Error(), "only public clients") {
			t.Errorf("%s: err %v, want the public-client refusal", name, err)
		}
	}
}
