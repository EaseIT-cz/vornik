package projectwizard

import (
	"strings"
	"testing"
)

// Issue #1600: IsSafeProjectID is the single shared filename-safety
// rule for project IDs (previously duplicated as isSafeProjectID and
// safeProjectConfigID). Answers pinned to the pre-deduplication rule.
func TestIsSafeProjectID(t *testing.T) {
	cases := []struct {
		name string
		id   string
		want bool
	}{
		{"empty", "", false},
		{"single dot", ".", false},
		{"double dot", "..", false},
		{"slash", "a/b", false},
		{"backslash", `a\b`, false},
		{"leading dash", "-lead", true},
		{"normal name", "my-project_1", true},
		{"too long", strings.Repeat("a", 129), false},
		{"at limit", strings.Repeat("a", 128), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSafeProjectID(tc.id); got != tc.want {
				t.Errorf("IsSafeProjectID(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}
