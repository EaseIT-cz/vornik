package datasubject

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormaliseEmail(t *testing.T) {
	for in, want := range map[string]string{
		"Jane Doe <Jane.Doe@Example.COM>": "jane.doe@example.com",
		"  UPPER@EXAMPLE.ORG  ":           "upper@example.org",
		"plain@example.net":               "plain@example.net",
	} {
		got, err := NormaliseEmail(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("NormaliseEmail(%q) = %q, want %q", in, got, want)
		}
	}

	// Gmail-style +tags and dots must survive: treating a+x@ as a@ would merge
	// two identifiers on a provider-specific convention.
	for _, in := range []string{"a+tag@example.com", "a.b@example.com"} {
		got, err := NormaliseEmail(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got != in {
			t.Errorf("NormaliseEmail must not canonicalise %q into %q — that merges people", in, got)
		}
	}

	for _, bad := range []string{"", "   ", "not-an-address", "@example.com", "user@"} {
		if _, err := NormaliseEmail(bad); err == nil {
			t.Errorf("NormaliseEmail(%q) should error", bad)
		}
	}
}

func TestBinding_Validate(t *testing.T) {
	if err := (Binding{}).Validate(); err == nil {
		t.Error("an empty binding must be refused")
	}
	// An identifier may not claim more confidence than its source allows —
	// the same rule links obey, since both feed the same reports.
	bad := Binding{Identifiers: []Identifier{{
		Kind: KindEmail, Value: "a@b.c",
		Source: SourceKGExtraction, Confidence: ConfidenceCertain,
	}}}
	err := bad.Validate()
	if err == nil {
		t.Fatal("an over-confident identifier must be refused")
	}
	if !strings.Contains(err.Error(), "maximum") {
		t.Errorf("error should name the ceiling: %v", err)
	}
	// A malformed identifier is refused rather than persisted half-formed.
	if err := (Binding{Identifiers: []Identifier{{Kind: "", Value: "x",
		Source: SourceAuthenticated, Confidence: ConfidenceCertain}}}).Validate(); err == nil {
		t.Error("an identifier with no kind must be refused")
	}
	// A link naming an uncovered table is refused through Link.Validate.
	if err := (Binding{Links: []Link{{Table: "tool_audit_log", RowID: "r",
		Source: SourceAuthenticated, Confidence: ConfidenceCertain,
		Exclusivity: ExclusiveRow}}}).Validate(); err == nil {
		t.Error("a link to an uncovered table must be refused")
	}
}

// Every binder's output must pass Validate, or a binder could persist evidence
// the rest of the system considers malformed.
// GitHub #478, GDPR design §7 "binder determinism": the same input produces the
// same links with the same source and confidence. The persisted path is pinned
// on the Postgres lane by TestIntegrationKGBind_SameInputSameLinks. Each binder
// runs twice per input, including inputs that normalise to one value
// (whitespace, a confidence above the source ceiling), and the bindings must be
// identical.
func TestBinders_SameInputSameBinding(t *testing.T) {
	cases := []struct {
		name string
		a, b func() (Binding, error)
	}{
		{"kg extraction",
			func() (Binding, error) { return BindKGExtraction("ent-1", "chunk-1", "p", ConfidencePossible) },
			func() (Binding, error) { return BindKGExtraction("ent-1", "chunk-1", "p", ConfidenceCertain) }},
		{"kg entity row",
			func() (Binding, error) { return BindKGEntityRow("ent-1", "p", "") },
			func() (Binding, error) { return BindKGEntityRow(" ent-1", "p", ConfidenceProbable) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			first, err := c.a()
			if err != nil {
				t.Fatalf("first: %v", err)
			}
			for run, fn := range []func() (Binding, error){c.a, c.b} {
				got, err := fn()
				if err != nil {
					t.Fatalf("run %d: %v", run, err)
				}
				if !reflect.DeepEqual(got, first) {
					t.Fatalf("run %d differs:\n got  %+v\n want %+v", run, got, first)
				}
			}
		})
	}
}

// TestBindKGExtraction covers the first production binder (chat memory-write
// design D4.1): a resolved PERSON entity becomes a kg_entity identifier plus a
// post-insert link to the chat_memory chunk it was found in.
func TestBindKGExtraction(t *testing.T) {
	t.Run("identifier and link at the source ceiling", func(t *testing.T) {
		b, err := BindKGExtraction("ent-42", "chunk-7", "proj-x", ConfidencePossible)
		if err != nil {
			t.Fatalf("BindKGExtraction: %v", err)
		}
		if len(b.Identifiers) != 1 || b.Identifiers[0].Kind != KindKGEntity || b.Identifiers[0].Value != "ent-42" {
			t.Fatalf("want one kg_entity identifier for ent-42; got %+v", b.Identifiers)
		}
		if b.Identifiers[0].Source != SourceKGExtraction || b.Identifiers[0].Confidence != ConfidencePossible {
			t.Errorf("identifier source/confidence = %s/%s, want kg_extraction/possible", b.Identifiers[0].Source, b.Identifiers[0].Confidence)
		}
		if len(b.Links) != 1 {
			t.Fatalf("want one link; got %+v", b.Links)
		}
		l := b.Links[0]
		if l.Table != TableProjectMemoryChunks || l.RowID != "chunk-7" || l.ProjectID != "proj-x" {
			t.Errorf("link target wrong: %+v", l)
		}
		if l.Confidence != ConfidencePossible || l.Exclusivity != SharedRow {
			t.Errorf("link confidence/exclusivity = %s/%s, want possible/shared", l.Confidence, l.Exclusivity)
		}
	})

	t.Run("clamps a too-high confidence to the ceiling", func(t *testing.T) {
		// A caller must not be able to smuggle `certain` past AddIdentifier
		// (which does not re-validate) — the binder clamps to the ceiling.
		for _, in := range []Confidence{ConfidenceCertain, ConfidenceProbable, Confidence("")} {
			b, err := BindKGExtraction("ent-1", "chunk-1", "p", in)
			if err != nil {
				t.Fatalf("BindKGExtraction(%q): %v", in, err)
			}
			if b.Identifiers[0].Confidence != ConfidencePossible || b.Links[0].Confidence != ConfidencePossible {
				t.Errorf("confidence %q was not clamped to possible: id=%s link=%s",
					in, b.Identifiers[0].Confidence, b.Links[0].Confidence)
			}
		}
	})

	t.Run("identifier only when no chunk id is known yet", func(t *testing.T) {
		b, err := BindKGExtraction("ent-9", "", "", ConfidencePossible)
		if err != nil {
			t.Fatalf("BindKGExtraction: %v", err)
		}
		if len(b.Links) != 0 {
			t.Errorf("no link should be produced without a chunk id; got %+v", b.Links)
		}
		if len(b.Identifiers) != 1 {
			t.Errorf("the identifier must still be produced; got %+v", b.Identifiers)
		}
	})

	t.Run("empty match id is rejected", func(t *testing.T) {
		if _, err := BindKGExtraction("  ", "chunk-1", "p", ConfidencePossible); err == nil {
			t.Error("an empty match id must be rejected")
		}
	})

	// Guards the I2 assumption: the ceiling this binder clamps to IS the
	// SourceKGExtraction default. If that default is ever raised, this fails
	// and forces a re-think rather than silently over-claiming.
	t.Run("ConfidencePossible is the SourceKGExtraction default", func(t *testing.T) {
		got, err := DefaultConfidence(SourceKGExtraction)
		if err != nil || got != ConfidencePossible {
			t.Fatalf("DefaultConfidence(kg_extraction) = %q,%v; want possible", got, err)
		}
	})
}
