// Package groomingtext holds the text rules the daemon applies to what the
// weekly grooming's reporter writes (github-app-channel design, amendment
// 2026-12-25, GitHub #1336): no sentence that claims nothing shipped, no
// second heading, and no working set entry the check step did not list.
//
// The rules read English words. They miss a paraphrase, another language and
// a claim put in quotation marks; the design lists what they cannot catch.
package groomingtext

import (
	"regexp"
	"strings"
)

var (
	// quoted is text a comment cites, not claims: code, quotation marks.
	quoted = regexp.MustCompile("`[^`\n]*`|\"[^\"\n]*\"|“[^”\n]*”")
	// quotedLine is a block quote or a checklist line.
	quotedLine = regexp.MustCompile(`(?m)^[ \t]*(?:>|[-*+][ \t]+\[[ xX]\]).*$`)
	// sentenceEnd is a full stop, ! or ? before a space or the line's end. A
	// point inside a version or a file name ends nothing.
	sentenceEnd = regexp.MustCompile(`[.!?]+[)*_]*(?:[ \t]+|$)`)
	token       = regexp.MustCompile(`[\pL\pN_]+(?:['’][\pL]+)?|[,;:()—–]`)
	// noWorkYet are claims without a verb the word scan knows.
	noWorkYet = regexp.MustCompile(`(?i)\bno (?:(?:actual|code|known|real|visible) )?(?:fix|work|code|implementation|progress|commits?|changes?) (?:yet|so far|exists?|(?:is |are )?on (?:the )?(?:main|default branch))\b` +
		`|\b(?:yet|still) to (?:ship|land|be (?:shipped|landed|merged|implemented|built|delivered))\b` +
		`|\b(?:unshipped|unimplemented)\b` +
		`|\bno progress\b`)
	// onlyMarkup is what is left of a line whose sentences were all removed.
	onlyMarkup = regexp.MustCompile(`^[\s>*_#+.)-]*(?:\d+[.)][\s*_]*)?$`)
)

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

var (
	negators = words("no nothing none not never neither nobody")
	// shippedWords say work reached the default branch.
	shippedWords = words("ship shipped land landed merged implemented built delivered")
	// weakWords also describe a decision, a study or a date ("the pilot is not
	// completed"), so they count only beside a word for the work.
	weakWords = words("done fixed released completed resolved addressed started begun")
	workWords = words("work fix fixes code implementation change changes commit commits issue bug enhancement feature nothing none")
	// stopWords end the clause the scan reads backwards.
	stopWords = words("and but or while whether if that which until before after since because when once to evidence " +
		"confirm confirmed check checked checking known clear sure remains remain left open , ; : ( ) — –")
	modals = words("must should shall will would can may might could " +
		"mustn't shouldn't won't wouldn't can't couldn't")
)

// scanWords is how far before the verb the negation may stand.
const scanWords = 9

// claimsNothingShipped reports whether one sentence, its quotations blanked,
// says that no work shipped.
func claimsNothingShipped(sentence string) bool {
	if noWorkYet.MatchString(sentence) {
		return true
	}
	toks := token.FindAllString(strings.ToLower(strings.ReplaceAll(sentence, "’", "'")), -1)
	for i, w := range toks {
		if shippedWords[w] || weakWords[w] {
			negated, work := negatedClause(toks, i)
			if negated && (shippedWords[w] || work) {
				return true
			}
		}
	}
	return false
}

// negatedClause reads back from the verb at toks[i] to the clause's start:
// is it negated, and does the clause name the work?
func negatedClause(toks []string, i int) (negated, work bool) {
	for j := i - 1; j >= 0 && j >= i-scanWords; j-- {
		w := toks[j]
		if stopWords[w] {
			break
		}
		work = work || workWords[w]
		if !negators[w] && !strings.HasSuffix(w, "n't") {
			continue
		}
		if next := toks[j+1]; next == "longer" || next == "only" {
			continue
		}
		// "must not ship before the audit" is a plan, not a claim.
		if modals[w] || j > 0 && w == "not" && modals[toks[j-1]] {
			continue
		}
		negated = true
	}
	return negated, work
}

// DropNothingShipped takes every sentence that claims nothing shipped out of
// body and returns the rest with the number taken out. With none, body comes
// back unchanged.
func DropNothingShipped(body string) (string, int) {
	blank := func(s string) string { return strings.Repeat(" ", len(s)) }
	masked := quotedLine.ReplaceAllStringFunc(quoted.ReplaceAllStringFunc(body, blank), blank)
	removed := 0
	var out []string
	at := 0
	for _, line := range strings.Split(masked, "\n") {
		original := body[at : at+len(line)]
		at += len(line) + 1
		var kept strings.Builder
		n, start := 0, 0
		cut := func(end int) {
			if claimsNothingShipped(line[start:end]) {
				n++
			} else {
				kept.WriteString(original[start:end])
			}
			start = end
		}
		for _, m := range sentenceEnd.FindAllStringIndex(line, -1) {
			cut(m[1])
		}
		if start < len(line) {
			cut(len(line))
		}
		removed += n
		if n == 0 {
			out = append(out, original)
			continue
		}
		if rest := strings.TrimRight(kept.String(), " \t"); !onlyMarkup.MatchString(rest) {
			out = append(out, rest)
		}
	}
	if removed == 0 {
		return body, 0
	}
	return strings.TrimSpace(strings.Join(out, "\n")), removed
}

// ownHeading is the first line the forge gate writes above every comment.
var ownHeading = regexp.MustCompile(`(?i)^[\s#*_]*Vornik weekly grooming(?:[,:]?\s*\d{4}-\d{2}-\d{2}|:)[*_]*:?[*_]*[ \t]*\n*`)

// DropHeading takes the grooming heading off the start of a body, because the
// forge gate writes its own.
func DropHeading(body string) string {
	return ownHeading.ReplaceAllString(body, "")
}
