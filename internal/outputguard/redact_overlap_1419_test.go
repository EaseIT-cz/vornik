package outputguard

import (
	"strings"
	"testing"
)

// GitHub #1419: findings that overlap, from pairs of shipped rules. Redact spliced from the
// back, so a marker of another length than its finding moved the end of the
// finding around it. All credentials are made up.
func TestRedact_1419_OverlappingFindings(t *testing.T) {
	const (
		slack  = "xoxb-1234567890"
		github = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
		jwt    = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlLWZvci10ZXN0cw"
		awsKey = "abcdefghijKLMNOPQRST0123456789uvwxyzTAIL"
		after  = " is the staging database, ask the data team before you change the schema or drop a table, thank you"
	)
	for name, tc := range map[string]struct{ body, want string }{
		// The inner marker is longer: the end of the AWS key stayed.
		"slack token inside an AWS secret": {
			"aws " + slack + " secret=" + awsKey + " end",
			"[REDACTED:aws_secret_key] end"},
		// The inner marker is shorter: text after the finding went too.
		"JWT as a database password": {
			"postgres://svc:" + jwt + "@db:5432/app" + after,
			"[REDACTED:connection_string]db:5432/app" + after},
		// The same near the end of the text: the outer finding was skipped.
		"token as half of a password, last words": {
			"see redis://default:hunter2-" + github + "@cache",
			"see [REDACTED:connection_string]cache"},
		"a token beside a key block": {
			"-----BEGIN PRIVATE KEY-----" + github + " x",
			"[REDACTED:private_key_block][REDACTED:github_pat] x"},
	} {
		t.Run(name, func(t *testing.T) {
			got := Redact(tc.body, Scan(tc.body))
			if got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			if strings.Contains(got, "TAIL") || strings.Contains(got, "hunter2") {
				t.Error("a part of the credential is still there")
			}
		})
	}
}
