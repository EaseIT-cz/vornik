package ui

import "strings"

// htmlPattern makes a regular expression of a manifest valid as a field's
// pattern: a browser reads it with the "v" flag, where a "-" that ends a
// character class has to be escaped (#1381). Go reads the result the same.
func htmlPattern(re string) string {
	return strings.ReplaceAll(strings.ReplaceAll(re, `\-]`, `-]`), `-]`, `\-]`)
}
