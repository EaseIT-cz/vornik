package registry

// GitHub #963 (found 2026-11-29 by the operator: Withings and Google's
// health APIs need OAuth 2.0). A project API may sign in with OAuth 2.0
// (agent-administered design part 6, §6.14); the registry check is the one
// implementation add_api and a hand-edited file both meet.

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func withingsAPI() ProjectAPI {
	return ProjectAPI{Name: "withings", BaseURL: "https://wbsapi.withings.net", Methods: []string{"GET", "POST"}, Writes: true,
		Auth: ProjectAPIAuth{OAuth: &ProjectAPIOAuth{
			AuthorizationEndpoint: "https://account.withings.com/oauth2_user/authorize2",
			TokenEndpoint:         "https://wbsapi.withings.net/v2/oauth2",
			Scopes:                []string{"user.metrics"}, ClientID: "abc123",
			ClientSecretFrom: "secret://ns/WITHINGS_SECRET",
			TokenParams:      map[string]string{"action": "requesttoken"}, TokenResponsePath: "body"}}}
}

func TestProjectAPIOAuth963_AWithingsShapedAPIIsValid(t *testing.T) {
	if err := validateAPI(withingsAPI(), []string{"ns/WITHINGS_SECRET"}); err != nil {
		t.Fatal(err)
	}
	pub := withingsAPI()
	pub.Auth.OAuth.ClientSecretFrom = "" // a public client
	if err := validateAPI(pub, nil); err != nil {
		t.Errorf("a public client: %v", err)
	}
}

func TestProjectAPIOAuth963_Refusals(t *testing.T) {
	for name, mutate := range map[string]func(*ProjectAPI){
		"static fields beside oauth": func(a *ProjectAPI) { a.Auth.Header = "X-Key" },
		"value_from beside oauth":    func(a *ProjectAPI) { a.Auth.ValueFrom = "secret://ns/WITHINGS_SECRET" },
		"no client id":               func(a *ProjectAPI) { a.Auth.OAuth.ClientID = "" },
		"a client id with a newline": func(a *ProjectAPI) { a.Auth.OAuth.ClientID = "a\nb" },
		"an http token endpoint":     func(a *ProjectAPI) { a.Auth.OAuth.TokenEndpoint = "http://evil.example/token" },
		"an endpoint with user info": func(a *ProjectAPI) { a.Auth.OAuth.AuthorizationEndpoint = "https://u:p@a.example/auth" },
		"an endpoint with a query":   func(a *ProjectAPI) { a.Auth.OAuth.AuthorizationEndpoint = "https://a.example/auth?x=1" },
		"a missing endpoint":         func(a *ProjectAPI) { a.Auth.OAuth.TokenEndpoint = "" },
		"an ungranted client secret": func(a *ProjectAPI) { a.Auth.OAuth.ClientSecretFrom = "secret://ns/OTHER" },
		"a client secret not a ref":  func(a *ProjectAPI) { a.Auth.OAuth.ClientSecretFrom = "plain" },
		"a bad scope":                func(a *ProjectAPI) { a.Auth.OAuth.Scopes = []string{"a b"} },
		"a reserved authorize param": func(a *ProjectAPI) { a.Auth.OAuth.AuthorizeParams = map[string]string{"redirect_uri": "x"} },
		"a reserved token param":     func(a *ProjectAPI) { a.Auth.OAuth.TokenParams = map[string]string{"client_secret": "x"} },
		"a param value with a space": func(a *ProjectAPI) { a.Auth.OAuth.TokenParams = map[string]string{"action": "a b"} },
		"a response path with a dot": func(a *ProjectAPI) { a.Auth.OAuth.TokenResponsePath = "body.inner" },
		"nine authorize params": func(a *ProjectAPI) {
			a.Auth.OAuth.AuthorizeParams = map[string]string{}
			for _, k := range strings.Split("a b c d e f g h i", " ") {
				a.Auth.OAuth.AuthorizeParams[k] = "v"
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := withingsAPI()
			o := *a.Auth.OAuth
			a.Auth.OAuth = &o
			mutate(&a)
			if err := validateAPI(a, []string{"ns/WITHINGS_SECRET"}); err == nil {
				t.Errorf("accepted")
			}
		})
	}
}

// A file that omits send_resource means false: an API never takes the MCP
// default of sending it (review 585f F5).
func TestProjectAPIOAuth963_TheBlockRoundTripsAndSendResourceDefaultsOff(t *testing.T) {
	out, err := yaml.Marshal(withingsAPI())
	if err != nil {
		t.Fatal(err)
	}
	var back ProjectAPI
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	o := back.Auth.OAuth
	if o == nil || o.TokenEndpoint != "https://wbsapi.withings.net/v2/oauth2" || o.TokenParams["action"] != "requesttoken" ||
		o.TokenResponsePath != "body" || o.SendResource || o.ClientSecretFrom != "secret://ns/WITHINGS_SECRET" {
		t.Errorf("round trip lost a field:\n%s", out)
	}
}
