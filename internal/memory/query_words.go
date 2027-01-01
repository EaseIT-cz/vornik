package memory

import (
	"slices"
	"strings"
	"unicode"
)

// The word test of the hint before a delegation (GitHub #1318). A fused score
// is a position: the best of the unrelated notes scores as high as a perfect
// match, so the score alone cannot say that a note is about the prompt. The
// numbers were measured; design 22, "Amendment 2026-12-24 (#1318)".
const (
	queryWordMinRunes = 4  // shorter words say little
	queryWordStem     = 6  // compare the first runes: "cluster" is "clustering"
	queryWordsRead    = 12 // a prompt names its task first
	queryWordsShared  = 3  // at least this many, and at least half
)

// queryCommonWords are long enough to count and too common to mean anything.
var queryCommonWords = strings.Fields(`about also been does each from have into made make
	more only over than that their them then there they this under what when which with work your`)

// SharesQueryWords reports whether a note holds at least half, and at least
// three, of the first distinct meaningful words of query. It suits languages
// written with spaces; in others it finds too few words and answers false.
func SharesQueryWords(query, note string) bool {
	want := meaningfulWords(query)
	if len(want) > queryWordsRead {
		want = want[:queryWordsRead]
	}
	have := meaningfulWords(note)
	shared := 0
	for _, w := range want {
		if slices.Contains(have, w) {
			shared++
		}
	}
	return shared >= queryWordsShared && 2*shared >= len(want)
}

// meaningfulWords returns the distinct word beginnings of s in order.
func meaningfulWords(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		runes := []rune(w)
		if len(runes) < queryWordMinRunes || slices.Contains(queryCommonWords, w) {
			continue
		}
		w = string(runes[:min(len(runes), queryWordStem)])
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}
