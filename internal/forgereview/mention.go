package forgereview

import "strings"

// MentionsHandle reports whether body @-mentions handle as a whole word,
// case-insensitively: "@vornik" counts, "@vornik-deploy" does not. Moved
// from the GitHub App channel for GitHub #1134 so the GitLab provider reads
// mentions by the same rule.
//
// The handle is a parameter because it is deployment-specific: a CE customer
// installs their own GitHub App under their own name, and a handle that
// happens to be a real account notifies a stranger every time the bot is
// addressed.
func MentionsHandle(body, handle string) bool {
	return len(mentionSpans(body, handle)) > 0
}

// DefuseHandle drops the "@" from every whole-word mention of handle, so a
// text Vornik posts can never address Vornik: neither MentionsHandle nor
// ParseCommandFor matches the result, and GitLab does not notify. A reply
// defused this way cannot start another reply (GitHub #1134,
// forge-provider-design.md §10.3a).
func DefuseHandle(body, handle string) string {
	// Repeat until nothing is left: dropping one "@" of "@@vornik" leaves
	// "@vornik" (code review 7cb8). Each pass removes at least one byte.
	for {
		out := defuseOnce(body, handle)
		if out == body {
			return out
		}
		body = out
	}
}

// defuseOnce drops the "@" of each mention mentionSpans finds.
func defuseOnce(body, handle string) string {
	spans := mentionSpans(body, handle)
	if len(spans) == 0 {
		return body
	}
	var b strings.Builder
	prev := 0
	for _, at := range spans {
		b.WriteString(body[prev:at]) // up to the "@"
		prev = at + 1                // skip it
	}
	b.WriteString(body[prev:])
	return b.String()
}

// mentionSpans returns the offset of the "@" of each whole-word mention of
// handle in body.
func mentionSpans(body, handle string) []int {
	handle = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(handle), "@"))
	if handle == "" {
		return nil
	}
	needle := "@" + strings.ToLower(handle)
	lower := strings.ToLower(body)
	var out []int
	for idx := 0; ; {
		hit := strings.Index(lower[idx:], needle)
		if hit < 0 {
			return out
		}
		pos := idx + hit
		end := pos + len(needle)
		// Word-start: the "@" opens a word, so an e-mail address
		// (a@vornik.example) is not a mention. Word-end: end of text, or a
		// byte that cannot continue a handle.
		start := pos == 0 || (!isMentionWordChar(lower[pos-1]) && lower[pos-1] != '.')
		if start && (end >= len(lower) || !isMentionWordChar(lower[end])) {
			out = append(out, pos)
		}
		idx = end
	}
}

// isMentionWordChar reports whether b (from the lowercased text) can
// continue a handle: a-z, 0-9, - and _, so "@vornik-deploy" is another
// handle.
func isMentionWordChar(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '-', b == '_':
		return true
	}
	return false
}
