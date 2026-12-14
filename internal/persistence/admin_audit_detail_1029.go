package persistence

import "encoding/json"

// AuditDetail returns a plain-text detail as the JSON object an
// AdminAuditEntry's Before or After must hold: {"detail": "<text>"}.
// Postgres stores both as JSONB and refuses plain text; SQLite accepts it,
// which is how plain-text details passed the tests and were lost in
// production (GitHub #1029, LLD 25 F5.1).
func AuditDetail(text string) string {
	b, _ := json.Marshal(map[string]string{"detail": text}) // a string map cannot fail to marshal
	return string(b)
}
