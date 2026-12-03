package agentadmin

// GitHub #963 (found 2026-11-29 by the operator: a Hermes-managed project
// could not connect Withings or Google's health APIs, whose OAuth 2.0
// tokens expire within hours). add_api's oauth2 mode (design part 6,
// §6.14).

import (
	"strings"
	"testing"
)

func withingsInput() AddAPIInput {
	return AddAPIInput{Project: "health", Name: "withings", BaseURL: "https://wbsapi.withings.net", Methods: []string{"GET", "POST"}, Writes: true,
		Auth: APIAuthInput{Mode: "oauth2",
			AuthorizationEndpoint: "https://account.withings.com/oauth2_user/authorize2",
			TokenEndpoint:         "https://wbsapi.withings.net/v2/oauth2",
			Scopes:                []string{"user.metrics"}, ClientID: "abc123", ClientSecretCredential: "WITHINGS_SECRET",
			TokenParams: map[string]string{"action": "requesttoken"}, TokenResponsePath: "body"}}
}

func TestAddAPI963_AnOAuthAPIRendersItsSignIn(t *testing.T) {
	tr := newTree(t, "hermes")
	tr.project("health")
	c := tr.render(VerbAddAPI, withingsInput())
	tr.mustClass(c, Widening)
	out := c.Ops[0].Content
	for _, want := range []string{"oauth:", `authorization_endpoint: "https://account.withings.com/oauth2_user/authorize2"`,
		`token_endpoint: "https://wbsapi.withings.net/v2/oauth2"`, `client_id: "abc123"`,
		`client_secret_from: "secret://hermes/WITHINGS_SECRET"`, `"action": "requesttoken"`, `token_response_path: "body"`, `"hermes/WITHINGS_SECRET"`} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "value_from") || strings.Contains(out, "header:") {
		t.Errorf("an oauth API rendered static auth:\n%s", out)
	}
	tr.apply(c)
	api := tr.state().Projects["hermes--health"].APIs[0]
	if api.OAuth == nil || api.OAuth.TokenParams["action"] != "requesttoken" || api.AuthRef != "" {
		t.Fatalf("state %+v", api)
	}
}

// The person approves every host the sign-in touches, bare and in order:
// base, sign-in, token (review 585f).
func TestAddAPI963_TheSentenceNamesTheThreeHostsAndTheSecret(t *testing.T) {
	tr := newTree(t, "hermes")
	tr.project("health")
	s := tr.render(VerbAddAPI, withingsInput()).Sentence
	base := strings.Index(s, "wbsapi.withings.net")
	signIn := strings.Index(s, "you sign in at account.withings.com")
	token := strings.Index(s, "client secret WITHINGS_SECRET is sent only to wbsapi.withings.net")
	if base < 0 || signIn < base || token < signIn {
		t.Errorf("sentence: %s", s)
	}
	pub := withingsInput()
	pub.Auth.ClientSecretCredential = ""
	if s := tr.render(VerbAddAPI, pub).Sentence; !strings.Contains(s, "you sign in at account.withings.com") || strings.Contains(s, "client secret") {
		t.Errorf("a public client's sentence: %s", s)
	}
}

func TestAddAPI963_Refusals(t *testing.T) {
	tr := newTree(t, "hermes")
	tr.project("health")
	for name, mutate := range map[string]func(*AddAPIInput){
		"a static credential too":   func(a *AddAPIInput) { a.Auth.Credential = "X" },
		"a header too":              func(a *AddAPIInput) { a.Auth.Header = "X-Key" },
		"an unknown mode":           func(a *AddAPIInput) { a.Auth.Mode = "saml" },
		"oauth fields without mode": func(a *AddAPIInput) { a.Auth.Mode = "" },
		"no client id":              func(a *AddAPIInput) { a.Auth.ClientID = "" },
		"an http token endpoint":    func(a *AddAPIInput) { a.Auth.TokenEndpoint = "http://evil.example/t" },
		"a bad secret name":         func(a *AddAPIInput) { a.Auth.ClientSecretCredential = "lower" },
		"a reserved token param":    func(a *AddAPIInput) { a.Auth.TokenParams = map[string]string{"redirect_uri": "x"} },
	} {
		t.Run(name, func(t *testing.T) {
			in := withingsInput()
			mutate(&in)
			if c := tr.render(VerbAddAPI, in); c.Class != Refused {
				t.Errorf("accepted: %s", c.Sentence)
			}
		})
	}
}

func TestAddAPI963_TheSignInAndTheClientSecretCanBeRequested(t *testing.T) {
	tr := newTree(t, "hermes")
	tr.project("health")
	tr.apply(tr.render(VerbAddAPI, withingsInput()))
	c := tr.render(VerbRequestCredential, RequestCredentialInput{Project: "health", Name: OAuthCredentialName("withings"), Purpose: "sign in", Kind: "oauth"})
	tr.mustClass(c, Widening)
	if c.Slot == nil || c.Slot.Server != "withings" || !strings.Contains(c.Sentence, "Tap Connect") {
		t.Fatalf("oauth slot %+v / %s", c.Slot, c.Sentence)
	}
	c = tr.render(VerbRequestCredential, RequestCredentialInput{Project: "health", Name: "WITHINGS_SECRET", Purpose: "the app's secret", Kind: "secret"})
	tr.mustClass(c, Widening)
	if !strings.Contains(c.Sentence, "the API withings's client secret") {
		t.Errorf("secret sentence: %s", c.Sentence)
	}
	// A static API has no sign-in to request.
	tr.apply(tr.render(VerbAddAPI, fioAPIIn("health")))
	if c := tr.render(VerbRequestCredential, RequestCredentialInput{Project: "health", Name: OAuthCredentialName("fio"), Purpose: "x", Kind: "oauth"}); c.Class != Refused {
		t.Errorf("a static API's sign-in was requestable: %s", c.Sentence)
	}
}

func fioAPIIn(project string) AddAPIInput {
	in := fioAPI()
	in.Project = project
	return in
}
