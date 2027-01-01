package writejudge

import (
	"strings"
	"testing"
)

// GitHub #1292: a change behind the stored part is a change, and mode enforce,
// which stores no text, names a text as mode judge does.
func TestText1292_TheHashIsOverTheWholeAnswer(t *testing.T) {
	long := strings.Repeat("a", MaxTextLen)
	one, two := Text("t", "s", long+"1"), Text("t", "s", long+"2")
	if !one.Cut || one.Body != two.Body || one.Hash() == two.Hash() {
		t.Errorf("cut %v, the same hash %v", one.Cut, one.Hash() == two.Hash())
	}
	short := Text("t", "s", "x\x00")
	bare := short.WithoutBody()
	if short.Cut || bare.Body != "" || !bare.Cut || bare.Hash() != short.Hash() || bare.Hash() == Text("t", "s2", "x\x00").Hash() {
		t.Errorf("%+v, %+v", short, bare)
	}
}
