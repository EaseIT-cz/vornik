package controlplane

import "testing"

// TestTargetsOverlap pins the overlap rule's answers of today (#1601):
// true iff the two rel-path sets share at least one path; empty/nil
// sets never overlap. The rule is shared with the console via the
// exported TargetsOverlap, so this table guards both surfaces.
func TestTargetsOverlap(t *testing.T) {
	cases := []struct {
		name string
		a, b []string
		want bool
	}{
		{"overlap shared second", []string{"a.yaml", "b.yaml"}, []string{"b.yaml", "c.yaml"}, true},
		{"disjoint", []string{"a.yaml"}, []string{"b.yaml"}, false},
		{"nil vs non-empty", nil, []string{"a.yaml"}, false},
		{"non-empty vs nil", []string{"a.yaml"}, nil, false},
		{"both nil", nil, nil, false},
		{"both empty", []string{}, []string{}, false},
		{"empty vs non-empty", []string{}, []string{"a.yaml"}, false},
		{"shared path not first in either", []string{"x.yaml", "y.yaml", "shared.yaml"}, []string{"p.yaml", "q.yaml", "shared.yaml"}, true},
		{"duplicate entries still overlap", []string{"a.yaml", "a.yaml"}, []string{"a.yaml"}, true},
		{"duplicate entries disjoint", []string{"a.yaml", "a.yaml"}, []string{"b.yaml", "b.yaml"}, false},
		{"identical sets", []string{"a.yaml", "b.yaml"}, []string{"a.yaml", "b.yaml"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TargetsOverlap(tc.a, tc.b); got != tc.want {
				t.Errorf("TargetsOverlap(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
