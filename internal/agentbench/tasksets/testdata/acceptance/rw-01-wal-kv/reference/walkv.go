package walkv

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
)

var ErrInvalid = errors.New("walkv: invalid key or value")

type Store struct {
	data map[string]string
	log  bytes.Buffer
}

func Open(log []byte) (*Store, error) {
	s := &Store{data: map[string]string{}}
	lines := strings.SplitAfter(string(log), "\n")
	for i, line := range lines {
		if line == "" {
			continue
		}
		if !strings.HasSuffix(line, "\n") {
			if i == len(lines)-1 {
				break // a torn last record
			}
		}
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		switch {
		case len(f) == 3 && f[0] == "put" && f[1] != "":
			s.data[f[1]] = f[2]
		case len(f) == 2 && f[0] == "del" && f[1] != "":
			delete(s.data, f[1])
		default:
			return nil, fmt.Errorf("walkv: malformed record %d: %q", i+1, line)
		}
		s.log.WriteString(line)
	}
	return s, nil
}

func valid(s string) bool { return !strings.ContainsAny(s, "\t\n") }

func (s *Store) Put(key, value string) error {
	if key == "" || !valid(key) || !valid(value) {
		return ErrInvalid
	}
	s.data[key] = value
	fmt.Fprintf(&s.log, "put\t%s\t%s\n", key, value)
	return nil
}

func (s *Store) Delete(key string) error {
	if key == "" || !valid(key) {
		return ErrInvalid
	}
	if _, ok := s.data[key]; !ok {
		return nil
	}
	delete(s.data, key)
	fmt.Fprintf(&s.log, "del\t%s\n", key)
	return nil
}

func (s *Store) Get(key string) (string, bool) { v, ok := s.data[key]; return v, ok }

func (s *Store) Keys() []string {
	out := make([]string, 0, len(s.data))
	for k := range s.data {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *Store) Log() []byte { return append([]byte(nil), s.log.Bytes()...) }

func (s *Store) Compact() {
	s.log.Reset()
	for _, k := range s.Keys() {
		fmt.Fprintf(&s.log, "put\t%s\t%s\n", k, s.data[k])
	}
}
