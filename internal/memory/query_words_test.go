package memory

import "testing"

// GitHub #1318: the evidence behind a hint when the score is only a position.
func TestSharesQueryWords(t *testing.T) {
	note := "Clustering: two daemons elect a leader; on failover the other daemon takes over."
	for _, tc := range []struct {
		name, query string
		want        bool
	}{
		{"same subject, other word endings", "Explain leader election and failover in a cluster", true},
		{"unrelated", "Write a bedtime story about a dragon who is afraid of thunder", false},
		{"two shared words are not enough", "leader failover", false},
		{"three of eight is less than half", "leader failover cluster invoice discount spring garden tomato", false},
		{"common words do not count", "what about them and their work with this", false},
		{"only the opening of a long prompt is read", "Explain cluster leader failover. " +
			"alpha1 bravo2 charlie3 delta4 echo55 foxtrot6 golf77 hotel8 india9 juliet kilo11 lima12 mike13 november", false},
		{"empty", "", false},
	} {
		if got := SharesQueryWords(tc.query, note); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if !SharesQueryWords("Explain cluster leader failover "+
		"alpha1 bravo2 charlie3 then thirteen more words that the test never reads because the opening is enough here",
		note+" alpha1 bravo2 charlie3") {
		t.Error("a long prompt whose opening matches must pass")
	}
}
