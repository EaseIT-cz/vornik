package registry

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"vornik.io/vornik/internal/integrations/dialguard"
)

// ProjectAPI is a per-project REST provider (agent-administered Vornik
// design §8.3; plan P4.5). In this release only agent-namespace projects
// declare them; operator projects use gateway.providers.
type ProjectAPI struct {
	Name    string         `yaml:"name" doc:"Name of this API connection, unique within the project."`
	BaseURL string         `yaml:"base_url" doc:"Base URL of the API; calls are made to paths under it."`
	Auth    ProjectAPIAuth `yaml:"auth,omitempty"`
	// Methods are the HTTP methods the API is approved for.
	Methods []string `yaml:"methods" doc:"HTTP methods the API is approved for."`
	// Writes is true exactly when Methods names a write (anything but GET
	// and HEAD). Writes are never called by a role: a workflow proposes
	// them, one approval each (plan P4.8).
	Writes bool `yaml:"writes,omitempty" doc:"True exactly when methods includes anything other than GET or HEAD. Roles never call writes: a workflow proposes them and each one needs an approval."`
	// Account is the label of the account this API connection acts as
	// (agent-administered design §22.2.1). Absent means the default account.
	Account string `yaml:"account,omitempty" doc:"Label of the account this API connection acts as. When absent, the default account is used."`
}

// ProjectAPIAuth injects one credential from a secret at call time. Header is
// the default placement; QueryParam supports legacy APIs that require key=.
type ProjectAPIAuth struct {
	Header     string `yaml:"header,omitempty" doc:"Header that carries the credential from value_from. The default placement; cannot be combined with query_param."`
	QueryParam string `yaml:"query_param,omitempty" doc:"Query parameter that carries the credential, for older APIs that require key=. Cannot be combined with header or prefix."`
	ValueFrom  string `yaml:"value_from,omitempty" doc:"The credential, as a secret:// reference to a secret listed in permissions.secrets; injected at call time. Required when header, query_param or prefix is set."`
	Prefix     string `yaml:"prefix,omitempty" doc:"Text put before the credential in the header, such as \"Bearer \" (at most 32 characters). Header auth only."`
	// OAuth signs the API in with OAuth 2.0 (GitHub #963); set, the static
	// fields above are empty and the token goes in Authorization: Bearer.
	OAuth *ProjectAPIOAuth `yaml:"oauth,omitempty"`
}

// APIReadMethods are the methods a role may call (plan P4.5).
// ProjectAPIOAuth is an API's OAuth 2.0 sign-in (agent-administered design
// part 6, §6.14): the authorization-code flow with PKCE, the user signing in
// on the approver device, and four provider options.
type ProjectAPIOAuth struct {
	AuthorizationEndpoint string   `yaml:"authorization_endpoint" doc:"URL of the provider's OAuth 2.0 authorization endpoint."`
	TokenEndpoint         string   `yaml:"token_endpoint" doc:"URL of the provider's OAuth 2.0 token endpoint, used for the code exchange and refresh."`
	Scopes                []string `yaml:"scopes,omitempty" doc:"OAuth scopes to request."`
	// ClientID is the app's public client id; ClientSecretFrom its client
	// secret as a secret:// reference, empty for a public client.
	ClientID         string `yaml:"client_id" doc:"Public OAuth client ID for the app."`
	ClientSecretFrom string `yaml:"client_secret_from,omitempty" doc:"A secret:// reference to the OAuth client secret; empty for a public client."`
	// SendResource sends the RFC 8707 resource parameter; omitted means
	// false (Google refuses it).
	SendResource bool `yaml:"send_resource,omitempty" doc:"Whether to send the RFC 8707 resource parameter during OAuth; omitted means false."`
	// AuthorizeParams ride the authorize request (Google: access_type,
	// prompt); TokenParams the code exchange and the refresh (Withings:
	// action); TokenResponsePath names the object the token response is
	// wrapped in (Withings: body).
	AuthorizeParams   map[string]string `yaml:"authorize_params,omitempty" doc:"Additional string parameters sent with the OAuth authorization request."`
	TokenParams       map[string]string `yaml:"token_params,omitempty" doc:"Additional string parameters sent with the OAuth authorization-code exchange and token refresh."`
	TokenResponsePath string            `yaml:"token_response_path,omitempty" doc:"Name of the object that wraps the OAuth token response."`
}

var (
	oauthScopeRe = regexp.MustCompile(`^[A-Za-z0-9._:/+-]{1,128}$`)
	oauthParamRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	oauthPathRe  = regexp.MustCompile(`^[a-z_]{1,32}$`)
	// oauthFlowParams are the parameters the flow sets itself; a provider
	// parameter may not name one.
	oauthFlowParams = map[string]bool{"response_type": true, "client_id": true, "redirect_uri": true, "state": true,
		"code_challenge": true, "code_challenge_method": true, "scope": true, "resource": true, "grant_type": true,
		"code": true, "client_secret": true, "refresh_token": true, "code_verifier": true}
)

var APIReadMethods = map[string]bool{"GET": true, "HEAD": true}

var (
	apiNameRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	apiHeaderRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	apiQueryRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	apiMethods  = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}
	// apiReservedHeaders are transport headers a credential must not set.
	apiReservedHeaders = map[string]bool{"host": true, "content-length": true, "transfer-encoding": true,
		"connection": true, "cookie": true, "te": true, "upgrade": true}
)

// HasWrites reports whether the API names a write method.
func (a ProjectAPI) HasWrites() bool {
	for _, m := range a.Methods {
		if !APIReadMethods[m] {
			return true
		}
	}
	return false
}

func validateAPIs(file string, p *Project) error {
	seen := map[string]bool{}
	for i, a := range p.APIs {
		field := fmt.Sprintf("apis[%d]", i)
		if err := validateAPI(a, p.Permissions.Secrets); err != nil {
			return ProjectValidationError{File: file, Field: field, Message: err.Error()}
		}
		if seen[a.Name] {
			return ProjectValidationError{File: file, Field: field, Message: fmt.Sprintf("the API %q is declared twice", a.Name)}
		}
		seen[a.Name] = true
	}
	return nil
}

func validateAPI(a ProjectAPI, granted []string) error {
	if !apiNameRe.MatchString(a.Name) || strings.HasSuffix(a.Name, "-write") {
		return fmt.Errorf("name %q must be a-z, 0-9, _ or - and not end in -write", a.Name)
	}
	if err := checkAPIBaseURL(a.BaseURL); err != nil {
		return err
	}
	if len(a.Methods) == 0 {
		return fmt.Errorf("API %q names no methods", a.Name)
	}
	for _, m := range a.Methods {
		if !apiMethods[m] {
			return fmt.Errorf("API %q: method %q must be one of GET, HEAD, POST, PUT, PATCH, DELETE", a.Name, m)
		}
	}
	if a.Writes != a.HasWrites() {
		return fmt.Errorf("API %q: writes must be true exactly when a write method (not GET or HEAD) is listed", a.Name)
	}
	return validateAPIAuth(a, granted)
}

func validateAPIAuth(a ProjectAPI, granted []string) error {
	au := a.Auth
	if au.OAuth != nil {
		if au.ValueFrom != "" || au.Header != "" || au.QueryParam != "" || au.Prefix != "" {
			return fmt.Errorf("API %q: auth.oauth replaces value_from, header, query_param and prefix", a.Name)
		}
		if err := ValidateAPIOAuth(*au.OAuth, granted); err != nil {
			return fmt.Errorf("API %q: auth.oauth: %w", a.Name, err)
		}
		return nil
	}
	if au.ValueFrom == "" {
		if au.Header != "" || au.QueryParam != "" || au.Prefix != "" {
			return fmt.Errorf("API %q: auth needs value_from", a.Name)
		}
		return nil
	}
	name, ok := strings.CutPrefix(au.ValueFrom, "secret://")
	if !ok || name == "" {
		return fmt.Errorf("API %q: value_from must be a secret:// reference", a.Name)
	}
	allowed := false
	for _, g := range granted {
		if g == name {
			allowed = true
		}
	}
	if !allowed {
		return fmt.Errorf("API %q: the secret %q is not in permissions.secrets", a.Name, name)
	}
	if au.Header != "" && au.QueryParam != "" {
		return fmt.Errorf("API %q: auth must use either header or query_param, not both", a.Name)
	}
	if au.QueryParam != "" {
		if !apiQueryRe.MatchString(au.QueryParam) {
			return fmt.Errorf("API %q: query_param %q is not usable", a.Name, au.QueryParam)
		}
		if au.Prefix != "" {
			return fmt.Errorf("API %q: prefix is only usable with header auth", a.Name)
		}
		return nil
	}
	if au.Header != "" && (!apiHeaderRe.MatchString(au.Header) || apiReservedHeaders[strings.ToLower(au.Header)]) {
		return fmt.Errorf("API %q: header %q is not a usable header name", a.Name, au.Header)
	}
	if strings.ContainsAny(au.Prefix, "\r\n\x00") || len(au.Prefix) > 32 {
		return fmt.Errorf("API %q: prefix is not usable", a.Name)
	}
	return nil
}

// ValidateAPIOAuth checks an API's OAuth 2.0 block (§6.14 items 1 and 2).
// add_api calls it too, so the agent path and a hand-edited file meet one
// check. granted is the project's permissions.secrets; nil skips the grant
// check (add_api grants the secret in the same change).
func ValidateAPIOAuth(o ProjectAPIOAuth, granted []string) error {
	for _, e := range []struct{ field, raw string }{{"authorization_endpoint", o.AuthorizationEndpoint}, {"token_endpoint", o.TokenEndpoint}} {
		if err := checkAPIBaseURL(e.raw); err != nil {
			return fmt.Errorf("%s: %w", e.field, err)
		}
	}
	if o.ClientID == "" || len(o.ClientID) > 256 || strings.ContainsAny(o.ClientID, "\r\n\x00") {
		return fmt.Errorf("client_id must be one line of at most 256 bytes")
	}
	if o.ClientSecretFrom != "" {
		name, ok := strings.CutPrefix(o.ClientSecretFrom, "secret://")
		if !ok || name == "" {
			return fmt.Errorf("client_secret_from must be a secret:// reference")
		}
		if granted != nil && !slices.Contains(granted, name) {
			return fmt.Errorf("the secret %q is not in permissions.secrets", name)
		}
	}
	if len(o.Scopes) > 20 {
		return fmt.Errorf("at most 20 scopes")
	}
	for _, sc := range o.Scopes {
		if !oauthScopeRe.MatchString(sc) {
			return fmt.Errorf("scope %q is not usable", sc)
		}
	}
	for field, params := range map[string]map[string]string{"authorize_params": o.AuthorizeParams, "token_params": o.TokenParams} {
		if len(params) > 8 {
			return fmt.Errorf("%s: at most 8 parameters", field)
		}
		for k, v := range params {
			if !oauthParamRe.MatchString(k) || !oauthParamRe.MatchString(v) {
				return fmt.Errorf("%s: %q=%q must be A-Z, a-z, 0-9, _, . or -, at most 64 each", field, k, v)
			}
			if oauthFlowParams[k] {
				return fmt.Errorf("%s: %q is set by the sign-in flow itself", field, k)
			}
		}
	}
	if o.TokenResponsePath != "" && !oauthPathRe.MatchString(o.TokenResponsePath) {
		return fmt.Errorf("token_response_path must be one key of a-z or _")
	}
	return nil
}

// checkAPIBaseURL accepts https anywhere and http only to a loopback host.
func checkAPIBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return fmt.Errorf("base_url %q must be a plain URL (no credentials, query or fragment)", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if dialguard.IsLoopbackHost(u.Hostname()) { // the one rule (#168)
			return nil
		}
	}
	return fmt.Errorf("base_url %q must be https (or http on this machine)", raw)
}
