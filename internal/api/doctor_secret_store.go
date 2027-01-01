package api

import (
	"context"
	"errors"
	"fmt"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secretstore"
)

// SetAgentSecretStore wires the secret_store_key check: the agent secret
// table and the master key's path (agent-administered Vornik design §8.1).
func (h *DoctorHandlers) SetAgentSecretStore(repo persistence.AgentSecretRepository, keyPath string) {
	h.agentSecrets, h.agentSecretKeyPath = repo, keyPath
}

// SetSignInsOpened wires the count of stored MCP sign-ins and of those that the
// given key opens.
func (h *DoctorHandlers) SetSignInsOpened(fn func(ctx context.Context, key []byte) (total, opened int, err error)) {
	h.signInsOpened = fn
}

// checkSecretStoreKey reports whether the stored agent credentials can be
// opened. A missing or wrong key while rows exist is an ERROR naming the key
// path, never a "missing secret" further down the line (plan Review Focus 2).
// One sampled row is enough to tell a wrong key from a right one: every row
// is sealed under keys derived from the same master.
func (h *DoctorHandlers) checkSecretStoreKey(ctx context.Context, _ bool) DoctorCheck {
	const name = "secret_store_key"
	if h.agentSecrets == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "agent secret store not wired"}
	}
	n, err := h.agentSecrets.CountAll(ctx)
	if err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: "could not count agent credentials: " + err.Error()}
	}
	// GitHub #625 item 4: operator credentials share the table; count them
	// apart, because a missing key masks them differently (they resolve from
	// the environment only, so servers that need one stay unregistered).
	ops := 0
	rows, lerr := h.agentSecrets.List(ctx, secretstore.OperatorCredentialsNamespace)
	if lerr == nil {
		ops = len(rows)
	}
	what := fmt.Sprintf("%d agent credential(s)", n-ops)
	if lerr != nil {
		// Review 1bae F1: say so rather than count operator rows as agent ones.
		what = fmt.Sprintf("%d credential(s) (operator credentials could not be counted: %v)", n, lerr)
	} else if ops > 0 {
		what = fmt.Sprintf("%d agent credential(s) and %d operator credential(s)", n-ops, ops)
	}
	masked := ""
	if ops > 0 {
		masked = "; until then the operator credentials resolve from the environment only, so MCP servers that need one stay unregistered"
	}
	key, kerr := secretstore.LoadKey(h.agentSecretKeyPath)
	out := h.checkAgentSecretsKey(ctx, n, what, masked, key, kerr)
	return h.addSignInsKey(ctx, out, key, kerr)
}

// addSignInsKey adds the MCP sign-ins to the check: they are sealed under the
// same key and may be all that an installation stores (GitHub #1507).
func (h *DoctorHandlers) addSignInsKey(ctx context.Context, out DoctorCheck, key []byte, kerr error) DoctorCheck {
	if h.signInsOpened == nil {
		return out
	}
	total, opened, err := h.signInsOpened(ctx, key)
	worse := func(status, msg string) DoctorCheck {
		if out.Status == "OK" || status == "ERROR" {
			out.Status = status
		}
		out.Message += "; " + msg
		return out
	}
	const remedy = "restore the key from a backup, or disconnect and connect these servers again"
	switch {
	case err != nil:
		return worse("WARNING", "could not check the MCP sign-ins: "+err.Error())
	case total == 0:
		return out
	case opened == total:
		return worse("OK", fmt.Sprintf("key opens all %d MCP sign-in(s)", total))
	case kerr != nil:
		return worse("ERROR", fmt.Sprintf("%d MCP sign-in(s) stored but the key at %s is missing or unreadable: %s", total, h.agentSecretKeyPath, remedy))
	default:
		return worse("ERROR", fmt.Sprintf("the key at %s does not open %d of %d MCP sign-in(s): %s", h.agentSecretKeyPath, total-opened, total, remedy))
	}
}

// checkAgentSecretsKey is the check's part for the n stored credentials.
func (h *DoctorHandlers) checkAgentSecretsKey(ctx context.Context, n int, what, masked string, key []byte, kerr error) DoctorCheck {
	const name = "secret_store_key"
	if n == 0 {
		// doctor-vacuous: the check ran and counted zero stored credentials, so
		// there is nothing a missing key could make unreadable.
		if kerr == nil {
			return DoctorCheck{Name: name, Status: "OK", Message: "key present; no agent credentials stored"}
		}
		return DoctorCheck{Name: name, Status: "OK", Message: "no agent credentials stored"}
	}
	if kerr != nil {
		return DoctorCheck{Name: name, Status: "ERROR", Message: fmt.Sprintf(
			"%s stored but the key at %s is missing or unreadable; restore it from the backup that holds the rows%s", what, h.agentSecretKeyPath, masked)}
	}
	if err := sampleOpens(ctx, h.agentSecrets, key); err != nil {
		if errors.Is(err, secretstore.ErrKeyUnavailable) {
			return DoctorCheck{Name: name, Status: "ERROR", Message: fmt.Sprintf(
				"the key at %s does not open the stored %s (a different key?)%s", h.agentSecretKeyPath, what, masked)}
		}
		return DoctorCheck{Name: name, Status: "WARNING", Message: "could not sample an agent credential: " + err.Error()}
	}
	return DoctorCheck{Name: name, Status: "OK", Message: what + "; key opens them"}
}

func sampleOpens(ctx context.Context, repo persistence.AgentSecretRepository, key []byte) error {
	st, err := secretstore.New(repo, key)
	if err != nil {
		return err
	}
	return st.SampleOpens(ctx)
}
