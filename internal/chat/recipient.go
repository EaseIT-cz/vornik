package chat

import (
	"net"
	"net/url"
	"strings"
)

// The recipient of an LLM call (GDPR data-subject rights design §4.24,
// GitHub #473): who received the prompt, recorded on every call so a
// subject's report can name the providers their rows reached (Art 19, Art
// 15(1)(c)). It is set per sub-provider kind when the provider is built.

// vendorOf names the organisation behind a kind that always calls one
// vendor. A kind absent here serves an operator-given endpoint and is
// named by that endpoint's host.
var vendorOf = map[string]string{
	"claude-cli":          "anthropic",
	"claude-subscription": "anthropic",
	"anthropic":           "anthropic", // an API key; an endpoint override is a proxy to it
	"codex-cli":           "openai",
	"codex-subscription":  "openai",
	"vertex":              "google",
	"ollama_cloud":        "ollama",
	"openrouter":          "openrouter", // which forwards to the model's vendor
}

// KindRecipient names a sub-provider's recipient: "<kind>:<vendor>" for a
// vendor kind, "bedrock:aws/<region>", "<kind>:<host>" for an
// operator-given endpoint, or "local" when that host is loopback
// (localhost, 127.0.0.0/8, ::1). A private address is not local: a third
// party may run the server (§4.24 item 1). Empty when nothing names it.
func KindRecipient(kind, endpoint, region string) string {
	if v, ok := vendorOf[kind]; ok {
		return kind + ":" + v
	}
	if kind == "bedrock" {
		if region == "" {
			return "bedrock:aws"
		}
		return "bedrock:aws/" + region
	}
	host := endpointHost(endpoint)
	if host == "" {
		return ""
	}
	if isLoopback(host) {
		return "local"
	}
	return kind + ":" + host
}

func endpointHost(endpoint string) string {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// recipientTag is embedded in every leaf provider: the recipient stamped by
// SubProviders.Add. A clone made by WithModel copies it.
type recipientTag struct{ recipient string }

// Recipient is the recipient stamped on this provider, or "".
func (t recipientTag) Recipient() string { return t.recipient }

// sent puts this client's recipient on its reply. Every leaf returns its replies
// through it, so the ledger names who got the prompt whatever model name the
// server answered with (GitHub #819).
func (t recipientTag) sent(resp *ChatResponse, err error) (*ChatResponse, error) {
	if resp != nil {
		resp.Recipient = t.recipient
	}
	return resp, err
}

func (t *recipientTag) setRecipient(r string) { t.recipient = r }

type recipientNamer interface{ Recipient() string }

type recipientSetter interface{ setRecipient(string) }

type unwrapper interface{ Unwrap() Provider }

// RecipientFor names the recipient a call to p for model reaches: through
// wrappers (Unwrap) and the router's route choice down to the leaf that
// carries it. "" when p names none, which the usage recorder counts as a
// missing recipient (§4.24 item 1).
func RecipientFor(p Provider, model string) string {
	if n, ok := leafFor(p, model).(recipientNamer); ok {
		return n.Recipient()
	}
	return ""
}

// leafFor is the provider a call to p for model reaches: through wrappers
// (Unwrap) and the router's route choice. nil when a wrapper holds none.
func leafFor(p Provider, model string) Provider {
	for i := 0; p != nil && i < 32; i++ {
		if r, ok := p.(*Router); ok {
			p, _, _ = r.providerFor(model)
			continue
		}
		u, ok := p.(unwrapper)
		if !ok {
			return p
		}
		p = u.Unwrap()
	}
	return nil
}

// StampRecipient sets r on the provider at or beneath p, for a client the
// daemon builds outside SubProviders.Add (chat.provider other than
// "router"). Reports whether a provider took it (GDPR design §4.24).
func StampRecipient(p Provider, r string) bool { return stampRecipient(p, r) }

// stampRecipient sets r on the first provider at or beneath p that holds a
// recipient. Reports whether one did.
func stampRecipient(p Provider, r string) bool {
	for i := 0; p != nil && i < 32; i++ {
		if s, ok := p.(recipientSetter); ok {
			s.setRecipient(r)
			return true
		}
		u, ok := p.(unwrapper)
		if !ok {
			return false
		}
		p = u.Unwrap()
	}
	return false
}
