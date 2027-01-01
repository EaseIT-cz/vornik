package chat

import "strings"

// FirstJSONObject returns the first balanced {...} object in s,
// respecting string literals and escapes so braces inside strings do
// not throw off the depth count. Returns ("", false) when there is no
// complete object. Single home for the helper formerly duplicated in
// internal/fixitdoctor and internal/projectwizard (#1615).
func FirstJSONObject(s string) (string, bool) {
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1], true
			}
		}
	}
	return "", false
}
