package secrets

import (
	"bytes"
	"regexp/syntax"
	"strings"
)

// A rule is run only over a text that holds one of the rule's needles: strings
// of which every match contains at least one (GitHub #1451; secret-leak phase 3
// design, the section of that number). bytes.Contains reads a text about a
// hundred times faster than the regexp engine steps through it.
//
// The needles come from the parsed expression, never from a list kept beside
// it: a list that an edited rule left behind would hide secrets without a word.

const (
	maxNeedles   = 16 // more than this and searching for them costs too much
	minNeedleLen = 2
)

// needlesOf returns the lower-case needles of a rule, or nil when it has none
// and must always run.
func needlesOf(expr string) [][]byte {
	re, err := syntax.Parse(expr, syntax.Perl) // the flags of regexp.Compile
	if err != nil {
		return nil
	}
	_, needles := literalsOf(re)
	var out [][]byte
	for _, n := range needles {
		out = append(out, []byte(n))
	}
	return out
}

// literalsOf describes what re matches, in lower case. exact, when not nil, is
// every string re can match. needles, when not nil, are strings of which every
// match contains at least one.
func literalsOf(re *syntax.Regexp) (exact, needles []string) {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText,
		syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []string{""}, nil
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			if r > 127 {
				return nil, nil
			}
		}
		return exactly([]string{strings.ToLower(string(re.Rune))})
	case syntax.OpCharClass:
		return exactly(classMembers(re.Rune))
	case syntax.OpCapture:
		return literalsOf(re.Sub[0])
	case syntax.OpPlus:
		_, needles = literalsOf(re.Sub[0])
		return nil, needles
	case syntax.OpRepeat:
		if re.Min > 0 {
			_, needles = literalsOf(re.Sub[0])
		}
		return nil, needles
	case syntax.OpAlternate:
		return alternateLiterals(re.Sub)
	case syntax.OpConcat:
		return concatLiterals(re.Sub)
	}
	return nil, nil
}

// exactly completes the answer for a part whose every match is known.
func exactly(set []string) (exact, needles []string) {
	if usableNeedles(set) {
		return set, set
	}
	return set, nil
}

func usableNeedles(set []string) bool {
	return len(set) > 0 && len(set) <= maxNeedles && shortest(set) >= minNeedleLen
}

func shortest(set []string) int {
	n := len(set[0])
	for _, s := range set[1:] {
		n = min(n, len(s))
	}
	return n
}

// classMembers lists the ASCII characters of a small class, lower-cased; nil
// for any other class.
func classMembers(ranges []rune) []string {
	var out []string
	seen := map[rune]bool{}
	for i := 0; i < len(ranges); i += 2 {
		if ranges[i+1] > 127 || ranges[i+1]-ranges[i] >= maxNeedles {
			return nil
		}
		for r := ranges[i]; r <= ranges[i+1]; r++ {
			low := r
			if 'A' <= r && r <= 'Z' {
				low += 'a' - 'A'
			}
			if !seen[low] {
				seen[low] = true
				out = append(out, string(low))
			}
		}
	}
	if len(out) > maxNeedles {
		return nil
	}
	return out
}

func alternateLiterals(subs []*syntax.Regexp) (exact, needles []string) {
	allExact, allNeedles := true, true
	for _, sub := range subs {
		e, n := literalsOf(sub)
		allExact = allExact && e != nil
		allNeedles = allNeedles && n != nil
		exact = append(exact, e...)
		needles = append(needles, n...)
	}
	if !allExact || len(exact) > maxNeedles {
		exact = nil
	}
	if !allNeedles || len(needles) > maxNeedles {
		needles = nil
	}
	return exact, needles
}

// concatLiterals joins neighbours whose matches are known ("gh", [pousr], "_")
// and keeps, of all candidates, the set whose shortest string is longest.
func concatLiterals(subs []*syntax.Regexp) (exact, needles []string) {
	consider := func(set []string) {
		if usableNeedles(set) && (needles == nil || shortest(set) > shortest(needles)) {
			needles = set
		}
	}
	run, whole := []string{""}, true
	for _, sub := range subs {
		e, n := literalsOf(sub)
		consider(n)
		if e != nil && len(run)*len(e) <= maxNeedles {
			var joined []string
			for _, a := range run {
				for _, b := range e {
					joined = append(joined, a+b)
				}
			}
			run = joined
			continue
		}
		consider(run)
		run, whole = []string{""}, false
		if e != nil {
			run = e
		}
	}
	consider(run)
	if whole {
		exact = run
	}
	return exact, needles
}

// foldedText returns text with ASCII letters in lower case, to search needles
// in. It returns nil when text holds one of the two characters outside ASCII
// that a case-insensitive expression equates with an ASCII letter: U+017F (s)
// and U+212A (k). Every rule then runs.
func foldedText(text []byte) []byte {
	if bytes.Contains(text, []byte("\u017f")) || bytes.Contains(text, []byte("\u212a")) {
		return nil
	}
	out := make([]byte, len(text))
	for i, c := range text {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

// mayMatch reports whether the rule can match a text whose foldedText is folded.
func (p compiledPattern) mayMatch(folded []byte) bool {
	if folded == nil || len(p.needles) == 0 {
		return true
	}
	for _, n := range p.needles {
		if bytes.Contains(folded, n) {
			return true
		}
	}
	return false
}

// tokenRuns returns the longest runs of at least minLen base64 characters
// (A-Z a-z 0-9 + / = _ -), the candidates of the entropy pass.
func tokenRuns(text []byte, minLen int) [][2]int {
	var out [][2]int
	start := 0
	for i := 0; i <= len(text); i++ {
		if i < len(text) && isTokenByte[text[i]] {
			continue
		}
		if i-start >= minLen {
			out = append(out, [2]int{start, i})
		}
		start = i + 1
	}
	return out
}

var isTokenByte = func() (t [256]bool) {
	for _, c := range []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=_-") {
		t[c] = true
	}
	return t
}()
