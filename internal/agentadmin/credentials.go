package agentadmin

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"

	"vornik.io/vornik/internal/agentns"
)

// RequestCredentialInput is request_credential (design §8.2). There is no
// value field: a value is entered only on the approver device's page.
type RequestCredentialInput struct {
	Project string `json:"project"`
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
	Kind    string `json:"kind"` // secret | oauth
}

// Credential kinds.
const (
	CredentialSecret = "secret"
	CredentialOAuth  = "oauth"
)

// CredentialSlot is a credential_slot request's typed content: which
// credential the device page asks for. Entering the value is the approval.
type CredentialSlot struct {
	Namespace string `json:"namespace"`
	Project   string `json:"project"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	// Server is the OAuth server a kind=oauth slot connects.
	Server string `json:"server,omitempty"`
	// UsedBy names each server (or API) that references the credential, as
	// "<name> at <host>", or "<name> in <project> at <host>" for another
	// project of the namespace (design §22.2.3 C5).
	UsedBy []string `json:"used_by"`
	// Account is the account the credential belongs to (C1 makes it one),
	// omitted for the default account with no identity.
	Account *AccountGrant `json:"account,omitempty"`
}

func lockCredential(ns, name string) string { return "credential:" + ns + "/" + name }

// requestCredential renders a credential slot. It writes no file: the server
// or API that uses the credential was approved when it was added, and the
// value goes to the secret store from the device page.
func (r *Renderer) requestCredential(st *State, raw json.RawMessage) Change {
	const verb = VerbRequestCredential
	ns := st.Namespace
	var in RequestCredentialInput
	if err := decodeStrict(raw, &in); err != nil {
		return refuse(verb, ns, "%v", err)
	}
	in.Project = projectSlug(ns, in.Project)
	pid := agentns.ID(ns, in.Project)
	p, ok := st.Projects[pid]
	if !ok {
		return refuse(verb, ns, "there is no project %q", pid)
	}
	if !credentialRe.MatchString(in.Name) || !agentns.ValidSecretName(in.Name) {
		return refuse(verb, ns, "credential %q must be A-Z, 0-9 or _ and start with a letter", in.Name)
	}
	if err := checkOneLine("purpose", in.Purpose, true); err != nil {
		return refuse(verb, ns, "%v", err)
	}
	var usedBy []string
	server := ""
	switch in.Kind {
	case CredentialSecret:
		usedBy = credentialUsersInNamespace(st, p, ns, in.Name)
	case CredentialOAuth:
		for _, s := range p.Servers {
			if s.OAuth && !strings.HasSuffix(s.Name, agentns.WriteSuffix) && OAuthCredentialName(s.Name) == in.Name {
				// One server per token name: OAuthCredentialName is
				// injective over server names (review 20261002-5d00 F3).
				server = s.Name
				usedBy = []string{s.Name + " at " + hostOf(s.URL)}
				break
			}
		}
		// An API that signs in with OAuth 2.0 (§6.14 item 5); its slot names
		// the API, which shares the token store's (project, name) key.
		for _, a := range p.APIs {
			if server == "" && a.OAuth != nil && OAuthCredentialName(a.Name) == in.Name {
				server = a.Name
				usedBy = []string{"the API " + a.Name + " at " + hostOf(a.BaseURL)}
			}
		}
	default:
		return refuse(verb, ns, "kind %q must be secret or oauth", in.Kind)
	}
	if len(usedBy) == 0 {
		return refuse(verb, ns, "no server or API of %s uses the %s credential %s; add the server first, or name the credential in a schedule's notify or in subscribe", pid, in.Kind, in.Name)
	}
	slot := &CredentialSlot{Namespace: ns, Project: pid, Name: in.Name, Kind: in.Kind, Server: server, UsedBy: usedBy}
	how := "Enter it on this page; your assistant will never see it. " + keyPausesAll
	if in.Kind == CredentialOAuth {
		how = "Tap Connect on this page to sign in there; your assistant will never see the sign-in."
	}
	// The account (design §22.2.3 C5): the credential's connections act as
	// one account (C1); a rotation says whose key it replaces.
	phrase, owner := credentialAccount(st, p, ns, in)
	slot.Account = owner
	accountClause := ""
	if phrase != "" {
		accountClause = " (" + phrase + ")"
	}
	rotation := ""
	if in.Kind == CredentialSecret && st.CredentialSet[in.Name] {
		label := "default"
		if owner != nil {
			label = owner.Label
		}
		rotation = " This replaces the key now stored for your " + label + " account; whichever account the new key belongs to is the one these connections will act as."
	}
	c := Change{
		Class: Widening,
		Slot:  slot,
		Locks: []string{lockCredential(ns, in.Name)},
		Sentence: "Your assistant (" + ns + ") asks you to add the credential " + in.Name + accountClause + " for " + pid +
			", used by " + strings.Join(usedBy, ", ") +
			". " + how + rotation,
		CallerText: []CallerText{{Label: purposeLabel, Text: in.Purpose}},
		accounts:   map[string]string{},
	}
	if phrase != "" {
		c.accounts[slotAccountKey] = phrase
	}
	if rotation != "" {
		c.accounts[slotRotationKey] = strings.TrimSpace(rotation)
	}
	return c
}

// keyPausesAll is said of every static key, a new one too (GitHub #1487): the
// daemon cannot tell which account a key belongs to, so its entry pauses every
// live standing approval of the namespace (design §22.2.16).
const keyPausesAll = "Entering it pauses all standing approvals of this assistant until you confirm them on the Standing approvals page."

// credentialUsers lists the project's servers that reference ns/name.
func credentialUsers(p *ProjectState, ns, name string) []string {
	ref := "secret://" + ns + "/" + name
	var out []string
	for _, s := range p.Servers {
		if s.AuthRef == ref && !strings.HasSuffix(s.Name, agentns.WriteSuffix) {
			out = append(out, s.Name+" at "+hostOf(s.URL))
		}
	}
	for _, a := range p.APIs {
		if a.AuthRef == ref {
			out = append(out, "the API "+a.Name+" at "+hostOf(a.BaseURL))
		}
		if a.OAuth != nil && a.OAuth.ClientSecretFrom == ref {
			out = append(out, "the API "+a.Name+"'s client secret, sent to "+hostOf(a.OAuth.TokenEndpoint))
		}
	}
	sort.Strings(out)
	return out
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

// OAuthCredentialName is the token slot of an OAuth server: OAUTH_ and the
// server name upper-cased, dashes as underscores.
func OAuthCredentialName(server string) string { return agentns.OAuthSlot(server) }
