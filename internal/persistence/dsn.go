package persistence

import "strings"

// EscapeDSNValue quotes a value for a libpq key=value DSN: empty becomes
// two single quotes, values containing whitespace, a single quote or a backslash are
// single-quoted with backslashes and quotes escaped, and plain values
// pass through unchanged. Single home for the quoting formerly duplicated
// as postgres.escapeDSNValue and dbbootstrap.dsnValue (issue #1615).
func EscapeDSNValue(value string) string {
	if value == "" {
		return "''"
	}
	if !strings.ContainsAny(value, " \t\r\n'\\") {
		return value
	}
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `'`, `\'`)
	return "'" + escaped + "'"
}
