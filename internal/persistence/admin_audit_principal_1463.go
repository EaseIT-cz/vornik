package persistence

import "strings"

// ConsolePrincipalPrefix starts the name of a person signed in in a browser, in
// every record of who did something: "console:<users.id>".
const ConsolePrincipalPrefix = "console:"

// earlierSessionPrefix started the same name in rows written before 2026-12-26
// (GitHub #1442, #1463). Those rows keep it.
const earlierSessionPrefix = "session:"

// AuditPrincipalNames is each name under which admin_audit can hold principal:
// for a signed-in person both, given either; for everyone else the one given.
// "session:admin" is no person: the admin gate calls every signed-in
// administrator that.
func AuditPrincipalNames(principal string) []string {
	id, ok := strings.CutPrefix(principal, ConsolePrincipalPrefix)
	if !ok {
		id, ok = strings.CutPrefix(principal, earlierSessionPrefix)
	}
	if !ok || id == "" || id == "admin" {
		return []string{principal}
	}
	return []string{ConsolePrincipalPrefix + id, earlierSessionPrefix + id}
}
