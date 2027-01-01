package metriclabel

import (
	"strings"
	"testing"
)

func TestCap_KeepsTheFirstAndFoldsTheRest(t *testing.T) {
	c := Cap{Max: 2}
	var got []string
	for _, v := range []string{"a", "b", "c", "a", "d", "b"} {
		got = append(got, c.Value(v))
	}
	if s := strings.Join(got, " "); s != "a b other a other b" {
		t.Fatalf("got %q", s)
	}
}
