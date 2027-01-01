package textutil

import "strings"

// ShellQuote quotes s as one word for a POSIX shell. Use it for every value in a
// command that a person copies or a shell runs.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
