package secrets

import "bytes"

// goTestName reports whether a long run of token characters is the name of a Go
// test (GitHub #1609). The entropy pass skips it; every other rule still looks at
// it. The start alone is not enough: the rest must read as words, which a random
// value does not: as a whole, and in each part between underscores.
//
// A path gets no such exemption: a URL carries a key right behind a readable path.
func goTestName(tok []byte) bool {
	if bytes.ContainsAny(tok, "-+=/") {
		return false
	}
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz"} {
		rest, ok := bytes.CutPrefix(tok, []byte(prefix))
		if !ok || len(rest) == 0 || !isUpper(rest[0]) && rest[0] != '_' {
			continue
		}
		if !madeOfWords(rest) {
			return false // also a key cut into short parts
		}
		for _, part := range bytes.Split(rest, []byte("_")) {
			if len(part) >= 8 && !madeOfWords(part) {
				return false
			}
		}
		return true
	}
	return false
}

// madeOfWords reports whether three in five letters of a part are small and its
// words have three letters or more on average. A capital that follows no other
// capital starts a word. A small letter behind a digit is in no word.
func madeOfWords(part []byte) bool {
	letters, small, words := 0, 0, 0
	prev := byte('0')
	for i, c := range part {
		switch {
		case isLower(c):
			if i > 0 && isDigit(prev) {
				return false
			}
			small++
			letters++
		case isUpper(c):
			letters++
			if !isUpper(prev) {
				words++
			}
		}
		prev = c
	}
	return small*5 >= letters*3 && letters >= words*3
}

func isLower(c byte) bool { return c >= 'a' && c <= 'z' }
func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
