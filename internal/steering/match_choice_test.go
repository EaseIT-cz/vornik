package steering

import "testing"

func TestMatchChoice(t *testing.T) {
	// Found by review, 2026-12-25: "I am not sure" recorded the option "no".
	const yesNo = `{"options":[{"id":"yes","label":"Ano"},{"id":"no","label":"Ne, děkuji"}]}`
	const two = `{"options":[{"id":"approve","label":"Yes go"},{"id":"reject","label":"Cancel"}]}`
	for name, tc := range map[string]struct{ meta, text, match, exact string }{
		"id":              {two, " Approve ", "approve", "approve"},
		"label":           {two, "cancel", "reject", "reject"},
		"id in the text":  {two, "I would approve this", "approve", ""},
		"label in a text": {two, "please cancel", "reject", ""},
		"id in a word":    {yesNo, "I am not sure", "", ""},
		"id as a word":    {yesNo, "No!", "no", ""},
		"label, a phrase": {yesNo, "NE DĚKUJI, raději zítra", "no", ""},
		"part of a label": {yesNo, "děkuji", "", ""},
		"accented letter": {`{"options":[{"id":"r","label":"Řím"}]}`, "Řím je hezký", "r", ""},
		"beside a letter": {`{"options":[{"id":"m","label":"M"}]}`, "Řím je hezký", "", ""},
		"id with a dash":  {`{"options":[{"id":"send-now","label":"Go"}]}`, "Yes, send-now!", "send-now", ""},
		"two options":     {two, "approve or cancel, you choose", "", ""},
		"the same label":  {`{"options":[{"id":"a","label":"Same"},{"id":"b","label":"Same"}]}`, "same", "", ""},
		"no match":        {two, "something else", "", ""},
		"no text":         {two, "  ", "", ""},
		"no options":      {`{}`, "approve", "", ""},
		"no metadata":     {"", "approve", "", ""},
		"broken metadata": {"{", "approve", "", ""},
		"empty id":        {`{"options":[{"id":"","label":"X"}]}`, "X", "", ""},
	} {
		if got := MatchChoice([]byte(tc.meta), tc.text); got != tc.match {
			t.Errorf("%s: match %q, want %q", name, got, tc.match)
		}
		if got := ExactChoice([]byte(tc.meta), tc.text); got != tc.exact {
			t.Errorf("%s: exact %q, want %q", name, got, tc.exact)
		}
	}
}
