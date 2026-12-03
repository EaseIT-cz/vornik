package cronnext

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type field struct {
	set  map[int]bool
	star bool // the field was "*" (unrestricted)
}

type Schedule struct{ min, hour, dom, month, dow field }

func parseField(s string, lo, hi int) (field, error) {
	f := field{set: map[int]bool{}, star: s == "*"}
	for _, part := range strings.Split(s, ",") {
		rng, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepS)
			if err != nil || n <= 0 {
				return f, fmt.Errorf("cronnext: bad step %q", part)
			}
			step = n
		}
		a, b := lo, hi
		if rng != "*" {
			as, bs, isRange := strings.Cut(rng, "-")
			x, err := strconv.Atoi(as)
			if err != nil {
				return f, fmt.Errorf("cronnext: bad value %q", part)
			}
			a, b = x, x
			if isRange {
				y, err := strconv.Atoi(bs)
				if err != nil {
					return f, fmt.Errorf("cronnext: bad value %q", part)
				}
				b = y
			} else if hasStep {
				b = hi
			}
		}
		if a < lo || b > hi || a > b {
			return f, fmt.Errorf("cronnext: %q out of range %d-%d", part, lo, hi)
		}
		for v := a; v <= b; v += step {
			f.set[v] = true
		}
	}
	return f, nil
}

func Parse(expr string) (*Schedule, error) {
	p := strings.Fields(expr)
	if len(p) != 5 {
		return nil, fmt.Errorf("cronnext: want 5 fields, got %d", len(p))
	}
	var s Schedule
	var err error
	for i, spec := range []struct {
		dst    *field
		lo, hi int
	}{{&s.min, 0, 59}, {&s.hour, 0, 23}, {&s.dom, 1, 31}, {&s.month, 1, 12}, {&s.dow, 0, 7}} {
		if *spec.dst, err = parseField(p[i], spec.lo, spec.hi); err != nil {
			return nil, err
		}
	}
	if s.dow.set[7] {
		s.dow.set[0] = true
	}
	return &s, nil
}

func (s *Schedule) dayMatches(t time.Time) bool {
	dom, dow := s.dom.set[t.Day()], s.dow.set[int(t.Weekday())]
	switch {
	case s.dom.star && s.dow.star:
		return true
	case s.dom.star:
		return dow
	case s.dow.star:
		return dom
	}
	return dom && dow
}

func (s *Schedule) Next(after time.Time) time.Time {
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.AddDate(5, 0, 0)
	for t.Before(limit) {
		if !s.month.set[int(t.Month())] || !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !s.hour.set[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if s.min.set[t.Minute()] {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}
