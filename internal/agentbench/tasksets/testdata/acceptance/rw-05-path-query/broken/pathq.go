package pathq

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type seg struct {
	kind  byte // 'n' name, 'i' index, '*' wildcard, 'r' recursive name
	name  string
	index int
}

func parse(path string) ([]seg, error) {
	if !strings.HasPrefix(path, "$") {
		return nil, fmt.Errorf("pathq: a path starts with $")
	}
	var out []seg
	p := path[1:]
	for p != "" {
		switch {
		case strings.HasPrefix(p, ".."), strings.HasPrefix(p, "."):
			kind, rest := byte('n'), p[1:]
			if strings.HasPrefix(p, "..") {
				kind, rest = 'r', p[2:]
			}
			n := 0
			for n < len(rest) && rest[n] != '.' && rest[n] != '[' {
				n++
			}
			if n == 0 {
				return nil, fmt.Errorf("pathq: empty name in %q", path)
			}
			out = append(out, seg{kind: kind, name: rest[:n]})
			p = rest[n:]
		case strings.HasPrefix(p, "["):
			end := strings.IndexByte(p, ']')
			if end < 0 {
				return nil, fmt.Errorf("pathq: unclosed [ in %q", path)
			}
			in := p[1:end]
			if in == "*" {
				out = append(out, seg{kind: '*'})
			} else {
				n, err := strconv.Atoi(in)
				if err != nil || n < 0 || strings.HasPrefix(in, "+") {
					return nil, fmt.Errorf("pathq: bad index %q", in)
				}
				out = append(out, seg{kind: 'i', index: n})
			}
			p = p[end+1:]
		default:
			return nil, fmt.Errorf("pathq: unexpected %q in %q", p, path)
		}
	}
	return out, nil
}

func children(v any) []any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]any, 0, len(keys))
		for _, k := range keys {
			out = append(out, x[k])
		}
		return out
	case []any:
		return x
	}
	return nil
}

func descend(v any, name string, out *[]any) {
	for _, c := range children(v) {
		descend(c, name, out)
	}
	if m, ok := v.(map[string]any); ok {
		if hit, ok := m[name]; ok {
			*out = append(*out, hit)
		}
	}
}

func Query(doc any, path string) ([]any, error) {
	segs, err := parse(path)
	if err != nil {
		return nil, err
	}
	cur := []any{doc}
	for _, s := range segs {
		var next []any
		for _, v := range cur {
			switch s.kind {
			case 'n':
				if m, ok := v.(map[string]any); ok {
					if hit, ok := m[s.name]; ok {
						next = append(next, hit)
					}
				}
			case 'i':
				if a, ok := v.([]any); ok && s.index < len(a) {
					next = append(next, a[s.index])
				}
			case '*':
				next = append(next, children(v)...)
			case 'r':
				descend(v, s.name, &next)
			}
		}
		cur = next
	}
	return cur, nil
}
