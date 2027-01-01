package secrets

import "testing"

// GitHub #1419: one rule for findings that overlap, whatever order they come in.
func TestRedact_1419_OverlapsShareOneMarker(t *testing.T) {
	const text = "0123456789abcdefghij"
	for name, tc := range map[string]struct {
		findings []Finding
		want     string
	}{
		"nested":              {[]Finding{{Type: "in", Start: 4, End: 6}, {Type: "out", Start: 2, End: 10}}, "01[REDACTED:out]abcdefghij"},
		"reaches further":     {[]Finding{{Type: "a", Start: 2, End: 6}, {Type: "b", Start: 5, End: 10}}, "01[REDACTED:a]abcdefghij"},
		"chain of three":      {[]Finding{{Type: "c", Start: 9, End: 12}, {Type: "a", Start: 2, End: 6}, {Type: "b", Start: 5, End: 10}}, "01[REDACTED:a]cdefghij"},
		"same start":          {[]Finding{{Type: "short", Start: 2, End: 4}, {Type: "long", Start: 2, End: 10}}, "01[REDACTED:long]abcdefghij"},
		"side by side":        {[]Finding{{Type: "b", Start: 5, End: 10}, {Type: "a", Start: 2, End: 5}}, "01[REDACTED:a][REDACTED:b]abcdefghij"},
		"to the last byte":    {[]Finding{{Type: "in", Start: 12, End: 13}, {Type: "out", Start: 10, End: 20}}, "0123456789[REDACTED:out]"},
		"malformed is no cut": {[]Finding{{Type: "x", Start: 3, End: 99}, {Type: "y", Start: -1, End: 2}, {Type: "z", Start: 7, End: 7}, {Type: "a", Start: 4, End: 5}}, "0123[REDACTED:a]56789abcdefghij"},
	} {
		t.Run(name, func(t *testing.T) {
			before := append([]Finding(nil), tc.findings...)
			if got := string(Redact([]byte(text), tc.findings)); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			for i := range before {
				if tc.findings[i] != before[i] {
					t.Errorf("the caller's findings were changed: %+v", tc.findings)
				}
			}
		})
	}
}
