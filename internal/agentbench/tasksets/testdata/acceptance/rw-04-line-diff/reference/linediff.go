package linediff

import (
	"fmt"
	"strings"
)

type Hunk struct {
	OldStart, OldLines, NewStart, NewLines int
	Lines                                  []string
}

type op struct {
	kind byte // ' ', '-', '+'
	text string
}

func script(a, b []string) []op {
	n, m := len(a), len(b)
	l := make([][]int, n+1)
	for i := range l {
		l[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				l[i][j] = l[i+1][j+1] + 1
			} else {
				l[i][j] = max(l[i+1][j], l[i][j+1])
			}
		}
	}
	var out []op
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			out = append(out, op{' ', a[i]})
			i, j = i+1, j+1
		case j == m || (i < n && l[i+1][j] >= l[i][j+1]):
			out = append(out, op{'-', a[i]})
			i++
		default:
			out = append(out, op{'+', b[j]})
			j++
		}
	}
	return out
}

func Diff(a, b []string, context int) []Hunk {
	ops := script(a, b)
	var changes []int
	for i, o := range ops {
		if o.kind != ' ' {
			changes = append(changes, i)
		}
	}
	if len(changes) == 0 {
		return nil
	}
	var hunks []Hunk
	start := 0
	for start < len(changes) {
		end := start
		for end+1 < len(changes) && changes[end+1]-changes[end]-1 <= 2*context {
			end++
		}
		lo := max(changes[start]-context, 0)
		hi := min(changes[end]+context, len(ops)-1)
		// line numbers: count old/new lines before lo
		oldBefore, newBefore := 0, 0
		for _, o := range ops[:lo] {
			if o.kind != '+' {
				oldBefore++
			}
			if o.kind != '-' {
				newBefore++
			}
		}
		h := Hunk{}
		for _, o := range ops[lo : hi+1] {
			h.Lines = append(h.Lines, string(o.kind)+o.text)
			if o.kind != '+' {
				h.OldLines++
			}
			if o.kind != '-' {
				h.NewLines++
			}
		}
		h.OldStart, h.NewStart = oldBefore+1, newBefore+1
		if h.OldLines == 0 {
			h.OldStart = oldBefore
		}
		if h.NewLines == 0 {
			h.NewStart = newBefore
		}
		hunks = append(hunks, h)
		start = end + 1
	}
	return hunks
}

func Unified(hunks []Hunk) string {
	var b strings.Builder
	for _, h := range hunks {
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
		for _, l := range h.Lines {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

func Apply(a []string, hunks []Hunk) ([]string, error) {
	var out []string
	pos := 0 // next unconsumed line of a (0-based)
	for k, h := range hunks {
		first := h.OldStart - 1
		if h.OldLines == 0 {
			first = h.OldStart
		}
		if first < pos || first > len(a) {
			return nil, fmt.Errorf("linediff: hunk %d out of order or range", k+1)
		}
		out = append(out, a[pos:first]...)
		pos = first
		for _, l := range h.Lines {
			kind, text := l[0], l[1:]
			switch kind {
			case ' ', '-':
				if pos >= len(a) || a[pos] != text {
					return nil, fmt.Errorf("linediff: hunk %d does not match at line %d", k+1, pos+1)
				}
				if kind == ' ' {
					out = append(out, text)
				}
				pos++
			case '+':
				out = append(out, text)
			}
		}
	}
	return append(out, a[pos:]...), nil
}
