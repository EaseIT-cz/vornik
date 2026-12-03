package iniround

import (
	"fmt"
	"strings"
)

type line struct {
	raw          string // without the newline
	sec, key     string
	isKV, isHead bool
}

type File struct {
	lines    []line
	trailing bool // the source ended with a newline
}

func Parse(src string) (*File, error) {
	f := &File{trailing: strings.HasSuffix(src, "\n") || src == ""}
	if src == "" {
		return f, nil
	}
	sec := ""
	for i, raw := range strings.Split(strings.TrimSuffix(src, "\n"), "\n") {
		t := strings.TrimSpace(raw)
		l := line{raw: raw, sec: sec}
		switch {
		case t == "" || strings.HasPrefix(t, ";") || strings.HasPrefix(t, "#"):
		case strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]"):
			sec = strings.TrimSpace(t[1 : len(t)-1])
			l.sec, l.isHead = sec, true
		case strings.Contains(t, "="):
			k, _, _ := strings.Cut(t, "=")
			l.key, l.isKV = strings.TrimSpace(k), true
		default:
			return nil, fmt.Errorf("iniround: line %d: not a section, comment or key = value", i+1)
		}
		f.lines = append(f.lines, l)
	}
	return f, nil
}

func value(raw string) string {
	_, v, _ := strings.Cut(raw, "=")
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		var b strings.Builder
		in := v[1 : len(v)-1]
		for i := 0; i < len(in); i++ {
			if in[i] == '\\' && i+1 < len(in) {
				i++
			}
			b.WriteByte(in[i])
		}
		return b.String()
	}
	return v
}

func (f *File) find(section, key string) int {
	at := -1
	for i, l := range f.lines {
		if l.isKV && l.sec == section && l.key == key && at < 0 {
			at = i
		}
	}
	return at
}

func (f *File) Get(section, key string) (string, bool) {
	if i := f.find(section, key); i >= 0 {
		return value(f.lines[i].raw), true
	}
	return "", false
}

func quote(v string) string {
	if v != strings.TrimSpace(v) || strings.ContainsAny(v, ";#\"\\") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
	}
	return v
}

func (f *File) Set(section, key, value string) {
	nl := line{raw: key + " = " + quote(value), sec: section, key: key, isKV: true}
	if i := f.find(section, key); i >= 0 {
		f.lines[i] = nl
		return
	}
	last := -1
	for i, l := range f.lines {
		if l.sec == section && (l.isKV || l.isHead) {
			last = i
		}
	}
	if last < 0 && section != "" {
		f.lines = append(f.lines, line{raw: "[" + section + "]", sec: section, isHead: true}, nl)
		f.trailing = true
		return
	}
	if last < 0 {
		f.lines = append([]line{nl}, f.lines...)
		return
	}
	f.lines = append(f.lines[:last+1], append([]line{nl}, f.lines[last+1:]...)...)
	if last+1 == len(f.lines)-1 {
		f.trailing = true
	}
}

func (f *File) String() string {
	var b strings.Builder
	for i, l := range f.lines {
		b.WriteString(l.raw)
		if i < len(f.lines)-1 || f.trailing {
			b.WriteByte('\n')
		}
	}
	return b.String()
}
