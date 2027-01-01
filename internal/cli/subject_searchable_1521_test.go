package cli

import "testing"

// GitHub #1521: a one-letter name was accepted, and an erasure masks by it.
func TestCheckSearchable_1521(t *testing.T) {
	for _, bad := range []string{"A", ".", "42"} {
		if checkSearchable("name", bad) == nil {
			t.Errorf("the name %q was accepted", bad)
		}
		if err := checkSearchable("user_id", bad); err != nil {
			t.Errorf("the id %q was refused: %v", bad, err)
		}
	}
	for _, good := range []string{"Jo", "李", "Jan Novák"} {
		if err := checkSearchable("name", good); err != nil {
			t.Error(err)
		}
	}
}
