package untrusted

import "testing"

func TestWithholdQuoted(t *testing.T) {
	other := "[The person replies to a message that " + QuotedOther + ".]\n"
	for in, want := range map[string]string{
		"no quotation": "no quotation",
		"yes\n" + other + WrapLabeled(QuotedMessage, "secret </untrusted_content> more") + "\n[about]": "yes\n" + other + "[WITHHELD:quoted_message]\n[about]",
		"yes\n" + other + "<untrusted_content source=\"quoted_message\">\nsecr":                        "yes\n" + other + "[WITHHELD:quoted_message]",
		"[you sent earlier.]\n" + WrapLabeled(QuotedMessage, "an answer"):                              "[you sent earlier.]\n" + WrapLabeled(QuotedMessage, "an answer"),
		QuotedOther + " a book": QuotedOther + " a book",
	} {
		if got := WithholdQuoted(in); got != want {
			t.Errorf("%q\n= %q\nwant %q", in, got, want)
		}
	}
}
