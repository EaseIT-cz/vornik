package config

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Named OpenAI-compatible endpoints of the chat router (GitHub #819; design
// 2026-12-23-chat-router-endpoints-design.md §2). Each entry of
// chat.router.endpoints is a sub-provider of kind "http:<name>", a string that
// works wherever a kind does.

// ChatEndpointConfig is one entry of chat.router.endpoints.
type ChatEndpointConfig struct {
	Endpoint string `yaml:"endpoint" doc:"Base URL of an OpenAI-compatible server, for example http://gpu-box:8080/v1. Required. A listed endpoint is on; route models to it with kind http:<name>. Read at start." since:"2027.1.0"`
	// APIKey never falls back to chat.api_key or another provider's (GitHub #620).
	APIKey         string `yaml:"api_key" doc:"This server's own API key. Empty sends no Authorization header; no other provider's key is ever used." since:"2027.1.0"`
	Model          string `yaml:"model" doc:"Model for a call that names none, when this endpoint is chat.router.default and chat.model is empty." since:"2027.1.0"`
	MaxTokens      int    `yaml:"max_tokens" doc:"Output-token cap for each call to this endpoint. 0 inherits chat.max_tokens." since:"2027.1.0"`
	QueueDepth     int    `yaml:"queue_depth" doc:"Maximum calls this endpoint runs at once, over all its routes; further calls wait. Set it to the server's slot count. 0: no limit." since:"2027.1.0"`
	QueueTimeoutMs int    `yaml:"queue_timeout_ms" doc:"How long, in milliseconds, a call may wait for this endpoint's queue before it fails with a route-overflow error. 0 waits as long as the caller does." since:"2027.1.0"`
}

const namedEndpointPrefix = "http:"

// ChatRouteKinds are the built-in kinds a route may name; the others are
// "http:<name>" of a configured endpoint.
var ChatRouteKinds = []string{
	"http", "vertex", "openrouter", "ollama_cloud", "bedrock", "claude-subscription",
	"anthropic", "codex-subscription", "claude-cli", "codex-cli",
}

// endpointName holds no dot, so chat.router.endpoints.<name> stays a dotted path.
var endpointName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// NamedEndpointKind reports whether a router kind is a named endpoint's, and
// its name.
func NamedEndpointKind(kind string) (name string, ok bool) {
	return strings.CutPrefix(kind, namedEndpointPrefix)
}

// EndpointKind is the router kind of the named endpoint.
func EndpointKind(name string) string { return namedEndpointPrefix + name }

// EndpointPath is the config key of the named endpoint.
func EndpointPath(name string) string { return "chat.router.endpoints." + name }

// NamedEndpoint is the entry a "http:<name>" kind names.
func (r ChatRouterConfig) NamedEndpoint(kind string) (ChatEndpointConfig, bool) {
	name, ok := NamedEndpointKind(kind)
	if !ok {
		return ChatEndpointConfig{}, false
	}
	ep, ok := r.Endpoints[name]
	return ep, ok
}

// EndpointNames lists the named endpoints in order.
func (r ChatRouterConfig) EndpointNames() []string {
	return slices.Sorted(maps.Keys(r.Endpoints))
}

// validateChatEndpoints refuses an unusable endpoint and every reference to one
// that is not configured. A dropped route would send its models to
// router.default, which can be a paid provider.
func (c *Config) validateChatEndpoints() error {
	r := c.Chat.Router
	for _, name := range r.EndpointNames() {
		if !endpointName.MatchString(name) {
			return fmt.Errorf("chat.router.endpoints: name %q must be lowercase letters, digits, - and _", name)
		}
		if err := r.Endpoints[name].validate(EndpointPath(name)); err != nil {
			return err
		}
	}
	if err := r.checkNamedKind("chat.router.default", r.Default); err != nil {
		return err
	}
	for _, kind := range r.ClientListProviders {
		if err := r.checkNamedKind("chat.router.client_list_providers", kind); err != nil {
			return err
		}
	}
	for i, rt := range r.Routes {
		if err := r.checkRoute(fmt.Sprintf("chat.router.routes[%d]", i), rt); err != nil {
			return err
		}
	}
	return nil
}

// checkNamedKind refuses a "http:<name>" that is not configured.
func (r ChatRouterConfig) checkNamedKind(where, kind string) error {
	if _, named := NamedEndpointKind(kind); !named {
		return nil
	}
	if _, ok := r.NamedEndpoint(kind); ok {
		return nil
	}
	if s := r.suggestKind(kind); s != "" {
		return fmt.Errorf("%s: kind %q names no entry of chat.router.endpoints; did you mean %s?", where, kind, s)
	}
	return fmt.Errorf("%s: kind %q names no entry of chat.router.endpoints (configured: %s)", where, kind, strings.Join(r.EndpointNames(), ", "))
}

func (r ChatRouterConfig) checkRoute(where string, rt ChatRouteConfig) error {
	name, named := NamedEndpointKind(rt.Kind)
	check := r.checkBuiltInKind
	if named {
		check = r.checkNamedKind
	}
	if err := check(where, rt.Kind); err != nil {
		return err
	}
	if named && (rt.QueueDepth != 0 || rt.QueueTimeoutMs != 0) {
		return fmt.Errorf("%s: an endpoint has one queue for all its routes; remove queue_depth and queue_timeout_ms here and set them on %s", where, EndpointPath(name))
	}
	if rt.StripPrefix && (!named || rt.Prefix == "") {
		return fmt.Errorf("%s: strip_prefix needs a prefix and a named endpoint (kind http:<name>)", where)
	}
	return nil
}

// checkBuiltInKind refuses a route kind the router cannot build: dropped, the
// route's models would go to router.default. A known kind that is not enabled
// is only warned of at start, as before.
func (r ChatRouterConfig) checkBuiltInKind(where, kind string) error {
	if slices.Contains(ChatRouteKinds, kind) || placeholderRe.MatchString(kind) {
		return nil
	}
	if s := r.suggestKind(kind); s != "" {
		return fmt.Errorf("%s: kind %q is unknown; did you mean %s?", where, kind, s)
	}
	return fmt.Errorf("%s: kind %q is unknown; use http:<name> of chat.router.endpoints or one of %s", where, kind, strings.Join(ChatRouteKinds, ", "))
}

// suggestKind is the kind that a misspelt one most likely means: the same after
// trimming, case-folding and reading "_" as "-" and "/" as ":", or an
// endpoint's bare name. "" when there is none.
func (r ChatRouterConfig) suggestKind(kind string) string {
	fold := func(s string) string {
		return strings.NewReplacer("_", "-", "/", ":").Replace(strings.ToLower(strings.TrimSpace(s)))
	}
	known := slices.Clone(ChatRouteKinds)
	for _, name := range r.EndpointNames() {
		known = append(known, EndpointKind(name))
	}
	for _, k := range known {
		if f := fold(k); f == fold(kind) || f == namedEndpointPrefix+fold(kind) {
			return k
		}
	}
	return ""
}

// endpointHosts names each endpoint with its host, for the restart warning:
// never a key, a path or user info.
func (r ChatRouterConfig) endpointHosts() string {
	var out []string
	for _, name := range r.EndpointNames() {
		host := "?"
		if u, err := url.Parse(strings.TrimSpace(r.Endpoints[name].Endpoint)); err == nil && u.Host != "" {
			host = u.Host
		}
		out = append(out, name+"="+host)
	}
	return strings.Join(out, ", ")
}

func (e ChatEndpointConfig) validate(path string) error {
	if e.MaxTokens < 0 || e.QueueDepth < 0 || e.QueueTimeoutMs < 0 {
		return fmt.Errorf("%s: max_tokens, queue_depth and queue_timeout_ms must not be negative", path)
	}
	if placeholderRe.MatchString(e.Endpoint) {
		return nil // checked before the environment is applied; judged again at start
	}
	// The messages never print the URL: it may hold a credential.
	u, err := url.Parse(strings.TrimSpace(e.Endpoint))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%s: endpoint must be an http or https URL with a host, for example http://gpu-box:8080/v1", path)
	}
	if u.User != nil {
		return fmt.Errorf("%s: endpoint must not carry credentials; use api_key", path)
	}
	// The URL is printed in logs and config show, so a key there would leak.
	if strings.ContainsAny(e.Endpoint, "?#") {
		return fmt.Errorf("%s: endpoint must not carry a query or a fragment; use api_key for a key", path)
	}
	return nil
}
