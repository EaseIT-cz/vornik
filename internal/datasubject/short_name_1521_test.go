package datasubject

import (
	"strings"
	"testing"
)

// GitHub #1521: a name inside other words removed whole texts about other
// people, in every project.
func TestAShortNameLeavesOtherTexts_1521(t *testing.T) {
	texts := []string{
		"The planning of the annual meeting is done, see Joanna's notes.",
		"Call the workshop about job 4421 and the liberty contract.",
		"Our euro service moved; order 12345678 was paid, invoice 2026-0042.",
		"Jana Nováková and Jan Novákovič signed. Petr a Pavel paid.",
		"Write to mary.ann@example.com or joann@example.com.",
		`{"note":"planning for 42 people","port":42,"annex":"aGVsbG8gYW5udWFsIGJvYXJk"}`,
		"Ann-Marie Sedláčková and Marie-Ann phoned, Li-Wei too.",
		"íjo, příjem", // the byte before "jo" is no letter by itself
	}
	for _, id := range []string{"Ann", "Jo", "Li", "An", "Bo", "A", "4", "42", "1", ".", "Rose", "Petra", "Jan Novák", "ann@example.com"} {
		for _, s := range texts {
			if got, ok := maskWork(s, strings.HasPrefix(s, "{"), []string{id}, true); got != s || !ok {
				t.Errorf("erasing %q changed\n  %s\nto\n  %s", id, s, got)
			}
		}
	}
}

// What names the person still goes, also in another spelling or encoding.
func TestAShortNameIsStillRemoved_1521(t *testing.T) {
	for _, c := range []struct{ id, text, want string }{
		{"Ann", "Planning with Ann, annually.", "Planning with [person removed], annually."},
		{"Jo", "Ask Jo about the job.", "Ask [person removed] about the job."},
		{"Will", "I will ask you, and Will.", ""},
		{"Jan Novák", "Jan Novák and Jan Nováková", "[person removed] and Jan Nováková"},
		{"Jan Novák", "saved as jan_novák.pdf", maskToken},
		{"Jan Novák", "login JanNovák1988", maskToken},
		{"ann@example.com", "ann [at] example dot com", maskToken},
		{"ann@example.com", "mail <ann@example.com>, mary.ann@example.com.", "mail <[person removed]>, mary.ann@example.com."},
		{"zoe.quill@example.com", "token em9lLnF1aWxsQGV4YW1wbGUuY29t", maskToken},
		{"7312904455", "chat 7312904455", "chat [person removed]"},
	} {
		got, ok := maskWork(c.text, false, []string{c.id}, true)
		if !ok || c.want != "" && got != c.want || got == c.text {
			t.Errorf("erasing %q: %q became %q, want %q", c.id, c.text, got, c.want)
		}
	}
}

// What is left because it is another word is counted, not passed over.
func TestALongerFormIsReported_1521(t *testing.T) {
	for text, want := range map[string]bool{
		"Poslali jsme to Novákovi.": true, "Jana Nováková": true, "Novák": false, "planning": false, "Ann, annex": false,
	} {
		if got := holdsLongerForm(text, []string{"Novák", "Ann"}); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// An account id that is a short number still says whose turn it is.
func TestAShortIDIsStillTheAuthor_1521(t *testing.T) {
	store := newFakeTranscripts()
	store.turns["m1"] = message("m1", "42", "my own words", nil)
	res := run(t, transcriptExecutor(store, fixedIDs{"42", "Anna Novak"}), transcriptPlan(TableTaskMessages, "m1"))
	w, ok := store.writes["m1"]
	if !ok || !strings.HasPrefix(*w.Fields["content"], tombstoneStart) {
		t.Errorf("their own message: %+v; %+v", w, res)
	}
}

// In a text nobody tied to the person, a one-word name must be written as a
// name: "will" is no person. In their own work it goes in any case.
func TestANameThatIsAWord_1521(t *testing.T) {
	const s = "I will mark the box."
	if got, _ := maskWork(s, false, []string{"Will", "Mark"}, true); got != s {
		t.Errorf("a text nobody linked became %q", got)
	}
	if got, _ := maskWork("bye, will", false, []string{"Will"}, false); got != "bye, [person removed]" {
		t.Errorf("the person's own work reads %q", got)
	}
}

// VerifyRedaction defers a shared text for "job" when the person is "Jo".
func TestVerifyShortIdentifierInsideWords_1521(t *testing.T) {
	if err := VerifyRedaction([]string{"Jo"}, "The job in the workshop."); err != nil {
		t.Errorf("a short name inside a word: %v", err)
	}
	if err := VerifyRedaction([]string{"."}, "Text."); err == nil {
		t.Error("punctuation only is no identifier, so nothing can be verified by it")
	}
}

// What such a text keeps is counted, so an erasure never looks complete by
// silence (review of #1521).
func TestANameLeftInSmallLettersIsCounted_1521(t *testing.T) {
	res := &ErasureResult{}
	if got, ok := res.workMasker([]string{"Ann"}, true)("ann called about the plan", false); !ok || got != "ann called about the plan" {
		t.Errorf("%q %v", got, ok)
	}
	res.workMasker([]string{"Ann"}, true)("planning", false)
	res.workMasker([]string{"Ann"}, true)("Ann called", false)
	if res.SmallLetters != 1 {
		t.Errorf("%d texts counted, want 1", res.SmallLetters)
	}
}

func TestSearchable_OneLetter_1521(t *testing.T) {
	for id, want := range map[string]bool{"é": false, "x": false, "李": true} {
		if Searchable(id) != want {
			t.Errorf("Searchable(%q) = %v", id, !want)
		}
	}
}
