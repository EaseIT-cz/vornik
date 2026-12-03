package linediff

// Acceptance suite for rw-04-line-diff (benchmark design, amendment
// #260/#790; §12.24). Written from the task's specification, never shown to
// the agents. Pinned API (all in the prompt):
//   type Hunk struct{ OldStart, OldLines, NewStart, NewLines int; Lines []string }
//   func Diff(a, b []string, context int) []Hunk
//   func Unified(hunks []Hunk) string
//   func Apply(a []string, hunks []Hunk) ([]string, error)
// Lines carry a one-character prefix: " " kept, "-" removed, "+" added; in a
// change, removals come before additions. Two changes separated by at most
// 2×context unchanged lines share one hunk.

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func accLines(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprint(i + 1)
	}
	return out
}

func accWith(a []string, at int, v string) []string {
	b := append([]string(nil), a...)
	b[at-1] = v
	return b
}

func TestAcceptance_EqualInputsHaveNoHunks(t *testing.T) {
	if h := Diff(accLines(5), accLines(5), 3); len(h) != 0 {
		t.Fatalf("hunks for equal inputs: %+v", h)
	}
}

func TestAcceptance_OneChangeWithContext(t *testing.T) {
	a := accLines(10)
	h := Diff(a, accWith(a, 5, "X"), 2)
	want := []Hunk{{OldStart: 3, OldLines: 5, NewStart: 3, NewLines: 5, Lines: []string{" 3", " 4", "-5", "+X", " 6", " 7"}}}
	if !reflect.DeepEqual(h, want) {
		t.Fatalf("Diff = %+v\nwant  %+v", h, want)
	}
	if got := Unified(h); got != "@@ -3,5 +3,5 @@\n 3\n 4\n-5\n+X\n 6\n 7\n" {
		t.Fatalf("Unified = %q", got)
	}
}

func TestAcceptance_NearbyChangesShareOneHunk(t *testing.T) {
	a := accLines(12)
	near := accWith(accWith(a, 3, "X"), 8, "Y") // 4 unchanged lines between, context 2
	if h := Diff(a, near, 2); len(h) != 1 {
		t.Fatalf("changes 4 lines apart with context 2: %d hunks, want 1", len(h))
	}
	far := accWith(accWith(a, 2, "X"), 9, "Y") // 6 unchanged lines between
	if h := Diff(a, far, 2); len(h) != 2 {
		t.Fatalf("changes 6 lines apart with context 2: %d hunks, want 2", len(h))
	}
}

func TestAcceptance_InsertionAtTheTop(t *testing.T) {
	h := Diff(nil, []string{"x"}, 3)
	if got := Unified(h); got != "@@ -0,0 +1,1 @@\n+x\n" {
		t.Fatalf("Unified = %q", got)
	}
	h = Diff([]string{"b", "c"}, []string{"a", "b", "c"}, 1)
	want := []Hunk{{OldStart: 1, OldLines: 1, NewStart: 1, NewLines: 2, Lines: []string{"+a", " b"}}}
	if !reflect.DeepEqual(h, want) {
		t.Fatalf("Diff = %+v\nwant  %+v", h, want)
	}
}

func TestAcceptance_ApplyRoundTrips(t *testing.T) {
	pairs := [][2][]string{
		{accLines(10), accWith(accLines(10), 5, "X")},
		{accLines(6), {"0", "1", "2", "4", "5", "6", "7"}},
		{{"a", "b", "c"}, {"c", "b", "a"}},
		{accLines(3), nil},
		{nil, accLines(3)},
	}
	for i, p := range pairs {
		for _, ctx := range []int{0, 1, 3} {
			got, err := Apply(p[0], Diff(p[0], p[1], ctx))
			if err != nil || strings.Join(got, "\n") != strings.Join(p[1], "\n") {
				t.Errorf("pair %d context %d: Apply = %q, %v; want %q", i, ctx, got, err, p[1])
			}
		}
	}
}

func TestAcceptance_ApplyRefusesAHunkWhoseContextDoesNotMatch(t *testing.T) {
	a := accLines(10)
	h := Diff(a, accWith(a, 5, "X"), 2)
	if _, err := Apply(accWith(a, 4, "changed"), h); err == nil {
		t.Fatal("a hunk was applied over a changed context line")
	}
	if _, err := Apply(accWith(a, 5, "changed"), h); err == nil {
		t.Fatal("a hunk was applied over a changed removed line")
	}
}
