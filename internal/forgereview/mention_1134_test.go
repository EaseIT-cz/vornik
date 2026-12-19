package forgereview

import "testing"

// GitHub #1134 (forge-provider-design.md §10.3a, review f6f6 B1 and 715c
// note 1): a reply is defused before it is posted, so neither the mention
// detector nor the command parser can read it as addressing the bot, and a
// reply cannot start another.
func TestDefuseHandle_1134(t *testing.T) {
	for _, body := range []string{
		"@vornik review",
		"Ask @Vornik full review, or @VORNIK pause.",
		"`@vornik` review",
		"see @vornik\n@vornik resume",
		"(@vornik)",
	} {
		out := DefuseHandle(body, "vornik")
		if MentionsHandle(out, "vornik") || ParseCommandFor("vornik", out) != CmdNone {
			t.Errorf("DefuseHandle(%q) = %q still addresses the bot", body, out)
		}
	}
	// Other handles and plain words are untouched.
	for _, keep := range []string{"@vornik-deploy please", "email a@vornik.example", "no mention here"} {
		if got := DefuseHandle(keep, "vornik"); got != keep {
			t.Errorf("DefuseHandle(%q) = %q, want unchanged", keep, got)
		}
	}
	if got := DefuseHandle("thanks @vornik!", "vornik"); got != "thanks vornik!" {
		t.Errorf("got %q", got)
	}
}

func TestMentionsHandle_1134(t *testing.T) {
	for body, want := range map[string]bool{
		"@vornik what is this?": true,
		"hey @Vornik.":          true,
		"@vornik-deploy":        false,
		"vornik":                false,
		"":                      false,
	} {
		if got := MentionsHandle(body, "vornik"); got != want {
			t.Errorf("MentionsHandle(%q) = %v, want %v", body, got, want)
		}
	}
	if MentionsHandle("@vornik", "") {
		t.Error("an empty handle mentions nothing")
	}
}

// An e-mail address is not a mention (the rule checked only the end of the
// handle; found writing DefuseHandle).
func TestMentionsHandle_EmailIsNotAMention_1134(t *testing.T) {
	if MentionsHandle("write to ops@vornik.example", "vornik") {
		t.Fatal("an e-mail address must not count as a mention")
	}
}

// Code review 7cb8: removing one "@" from "@@vornik" left a live
// "@vornik". DefuseHandle repeats until nothing addresses the bot.
func TestDefuseHandle_RepeatedAt_1134(t *testing.T) {
	for _, body := range []string{"@@vornik review", "@@@vornik", "x @@Vornik y"} {
		if out := DefuseHandle(body, "vornik"); MentionsHandle(out, "vornik") || ParseCommandFor("vornik", out) != CmdNone {
			t.Errorf("DefuseHandle(%q) = %q still addresses the bot", body, out)
		}
	}
}
