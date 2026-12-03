package config

// GitHub #972: which accounts may install an App. Empty allowed_accounts means
// the App's owner only; logins compare case-insensitively.

import "testing"

func TestGitHubAppAccounts972_TheOwnerByDefaultTheListWhenSet(t *testing.T) {
	g := GitHubAppRegistration{AppID: 1, Owner: "EaseIT-cz"}
	if !g.AccountAllowed("easeit-cz") || g.AccountAllowed("stranger") || g.AccountAllowed("") {
		t.Fatal("the default must allow the owner only, case-insensitively")
	}
	g.AllowedAccounts = []string{"grinco", "EaseIT-cz"}
	if !g.AccountAllowed("GRINCO") || !g.AccountAllowed("easeit-cz") || g.AccountAllowed("stranger") {
		t.Fatal("a stated list allows exactly its logins")
	}
}
