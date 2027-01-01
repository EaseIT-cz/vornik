package codespan

import "strings"

// Region is one piece of code markup in a chat message, and the value inside
// it that the reader copies (GitHub #1383). Spans above is a rough cover of
// what may be code; Find is exact, because a password is taken from it.
type Region struct {
	Start, End int    // byte range of the markup, delimiters included
	Value      string // the text between the delimiters, unchanged
	Block      bool   // a fenced block, not an inline span
}

// Find returns the code regions of text in order. The rules are CommonMark's:
// a run of n backticks closes at the next run of exactly n, a longer run lets
// the value hold backticks, and a fenced block is closed by a bare line of at
// least as many. An inline span stays on one line. Markup that is never closed
// is ordinary text.
func Find(text string) []Region {
	var out []Region
	unclosed := 0 // fences of this many backticks or more have no closing line
	for at := 0; ; {
		i := strings.IndexByte(text[at:], '`')
		if i < 0 {
			return out
		}
		open := at + i
		n := tickRun(text, open)
		r, ok := Region{}, false
		if n >= 3 && (unclosed == 0 || n < unclosed) {
			var fence bool
			if r, fence, ok = fencedAt(text, open, n); fence && !ok {
				unclosed = n
			}
		}
		if !ok {
			r, ok = inlineAt(text, open, n)
		}
		if !ok {
			at = open + n
			continue
		}
		out = append(out, r)
		at = r.End
	}
}

// Quote marks value as code so that Find returns exactly value.
func Quote(value string) string {
	longest := 0
	runs := map[int]bool{}
	for i := 0; i < len(value); i++ {
		if value[i] == '`' {
			n := tickRun(value, i)
			runs[n], longest = true, max(longest, n)
			i += n
		}
	}
	if strings.Contains(value, "\n") {
		fence := strings.Repeat("`", max(3, longest+1))
		return "\n" + fence + "\n" + value + "\n" + fence
	}
	if longest == 0 {
		return "`" + value + "`"
	}
	n := 2
	for runs[n] {
		n++
	}
	ticks := strings.Repeat("`", n)
	return ticks + " " + value + " " + ticks
}

func tickRun(s string, at int) int {
	return len(s) - at - len(strings.TrimLeft(s[at:], "`"))
}

func inlineAt(text string, open, n int) (Region, bool) {
	from := open + n
	for i := from; i < len(text) && text[i] != '\n'; i++ {
		if text[i] != '`' {
			continue
		}
		m := tickRun(text, i)
		if m != n {
			i += m - 1
			continue
		}
		v := text[from:i]
		// The space that keeps a backtick of the value off the delimiter.
		if n > 1 && len(v) > 2 && v[0] == ' ' && v[len(v)-1] == ' ' {
			v = v[1 : len(v)-1]
		}
		return Region{Start: open, End: i + n, Value: v}, strings.TrimSpace(v) != ""
	}
	return Region{}, false
}

// fencedAt reads the fenced block that the run at open starts. fence says that
// the run is an opening fence; ok, that the block is closed and not empty.
func fencedAt(text string, open, n int) (r Region, fence, ok bool) {
	lineStart := strings.LastIndexByte(text[:open], '\n') + 1
	indent := open - lineStart
	info, _, more := strings.Cut(text[open+n:], "\n")
	if strings.Trim(text[lineStart:open], " ") != "" || strings.Contains(info, "`") || !more {
		return Region{}, false, false
	}
	var lines []string
	for at := open + n + len(info) + 1; at <= len(text); {
		line, _, _ := strings.Cut(text[at:], "\n")
		bare := strings.TrimLeft(line, " ")
		if ticks := tickRun(bare, 0); ticks >= n && strings.TrimSpace(bare[ticks:]) == "" {
			v := strings.Join(lines, "\n")
			end := at + len(line) - len(bare) + ticks
			return Region{Start: lineStart, End: end, Value: v, Block: true}, true, strings.TrimSpace(v) != ""
		}
		lines = append(lines, line[min(indent, len(line)-len(bare)):])
		at += len(line) + 1
	}
	return Region{}, true, false
}
