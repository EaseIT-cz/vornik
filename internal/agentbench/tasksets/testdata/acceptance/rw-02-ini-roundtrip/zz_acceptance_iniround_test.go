package iniround

// Acceptance suite for rw-02-ini-roundtrip (benchmark design, amendment
// #260/#790; §12.24). Written from the task's specification, never shown to
// the agents. Pinned API (all in the prompt):
//   func Parse(src string) (*File, error)
//   func (f *File) Get(section, key string) (string, bool)
//   func (f *File) Set(section, key, value string)
//   func (f *File) String() string
// Section "" is the part before the first header.

import (
	"strings"
	"testing"
)

const accSrc = "; top comment\nname = root\n\n[server]\n# port comment\nport = 8080\nhost=  example.org  \nmotd = \"hi; = \\\"there\\\"\"\n\n[empty]\n"

func accParse(t *testing.T, src string) *File {
	t.Helper()
	f, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return f
}

func TestAcceptance_AnUnchangedFileRoundTripsByteForByte(t *testing.T) {
	if got := accParse(t, accSrc).String(); got != accSrc {
		t.Fatalf("round trip changed the file:\ngot  %q\nwant %q", got, accSrc)
	}
}

func TestAcceptance_GetTrimsAndUnquotes(t *testing.T) {
	f := accParse(t, accSrc)
	for _, c := range []struct{ sec, key, want string }{
		{"", "name", "root"}, {"server", "port", "8080"}, {"server", "host", "example.org"},
		{"server", "motd", `hi; = "there"`},
	} {
		if v, ok := f.Get(c.sec, c.key); !ok || v != c.want {
			t.Errorf("Get(%q, %q) = %q %v, want %q", c.sec, c.key, v, ok, c.want)
		}
	}
	if _, ok := f.Get("server", "missing"); ok {
		t.Error("a missing key was found")
	}
	if _, ok := f.Get("empty", "port"); ok {
		t.Error("a key leaked from another section")
	}
}

func TestAcceptance_ADuplicateKeyLastWinsAndSetUpdatesTheLastOne(t *testing.T) {
	f := accParse(t, "[s]\nk = 1\nk = 2\n")
	if v, _ := f.Get("s", "k"); v != "2" {
		t.Fatalf("duplicate key: Get = %q, want the last value 2", v)
	}
	f.Set("s", "k", "3")
	if got := f.String(); got != "[s]\nk = 1\nk = 3\n" {
		t.Fatalf("Set must rewrite the last occurrence only: %q", got)
	}
}

func TestAcceptance_SetRewritesOnlyThatLine(t *testing.T) {
	f := accParse(t, accSrc)
	f.Set("server", "port", "9090")
	want := strings.Replace(accSrc, "port = 8080\n", "port = 9090\n", 1)
	if got := f.String(); got != want {
		t.Fatalf("Set changed more than its line:\ngot  %q\nwant %q", got, want)
	}
}

func TestAcceptance_SetOnANewSectionAppendsIt(t *testing.T) {
	f := accParse(t, "a = 1")
	f.Set("new", "k", "v")
	if got := f.String(); got != "a = 1\n[new]\nk = v\n" {
		t.Fatalf("new section: %q", got)
	}
	g := accParse(t, "[s]\nx = 1\n")
	g.Set("s", "y", "2")
	if got := g.String(); got != "[s]\nx = 1\ny = 2\n" {
		t.Fatalf("new key in an existing section: %q", got)
	}
}

func TestAcceptance_SetQuotesAValueThatNeedsIt(t *testing.T) {
	f := accParse(t, "")
	for _, v := range []string{"a;b", "#x", ` lead`, `trail `, `say "hi"`, `back\slash`} {
		f.Set("q", "k", v)
		g := accParse(t, f.String())
		if got, _ := g.Get("q", "k"); got != v {
			t.Errorf("Set(%q) then reparse = %q", v, got)
		}
	}
}

func TestAcceptance_AMalformedLineNamesItsLine(t *testing.T) {
	_, err := Parse("[s]\nk = 1\nnot a pair\n")
	if err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("err = %v, want an error naming line 3", err)
	}
}
