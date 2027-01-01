package registry

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// Broker design §18 (a document input, GREEN at review 7514): a broker
// workflow may declare up to two top-level x-untrusted-document strings, each
// a bounded text document. These tests pin the load rules of §18.1 and §18.7
// (F2 the published rule, F6 the property name, F7 no application/json, F9
// refusals never echo the declaration's values).

func docProp(maxBytes any, mediaType string) map[string]any {
	return map[string]any{"type": "string", "description": "the text to review",
		"x-untrusted-document": map[string]any{"max_bytes": maxBytes, "media_type": mediaType}}
}

// §18.1: a valid declaration loads, and Documents lists it.
func TestBrokerDocument_ValidDeclarationLoads(t *testing.T) {
	b := inputBroker(obj(map[string]any{
		"design": docProp(float64(65536), "text/markdown"),
		"diff":   docProp(float64(262144), "text/x-diff"),
		"topic":  map[string]any{"type": "string", "x-untrusted": true, "maxLength": float64(512)},
	}))
	if err := b.Validate(); err != nil {
		t.Fatalf("a valid document declaration was refused: %v", err)
	}
	docs := b.Documents()
	if len(docs) != 2 || docs[0].Property != "design" || docs[1].Property != "diff" {
		t.Fatalf("Documents() = %+v", docs)
	}
	if docs[0].MaxBytes != 65536 || docs[0].MediaType != "text/markdown" || docs[0].Path() != "artifacts/in/design.md" {
		t.Fatalf("design = %+v, path %s", docs[0], docs[0].Path())
	}
	if docs[1].Path() != "artifacts/in/diff.diff" {
		t.Fatalf("diff path = %s", docs[1].Path())
	}
	// The document is not an x-untrusted string: it is never inlined, so it
	// is not wrapped either (§18.3), and it is not in the 1,024 budget.
	if got := b.UntrustedInputPaths(); len(got) != 1 || got[0] != "topic" {
		t.Fatalf("UntrustedInputPaths = %v", got)
	}
	if (BrokerDocument{Property: "a", MediaType: "text/plain"}).Path() != "artifacts/in/a.txt" {
		t.Fatal("text/plain is not staged as .txt")
	}
}

// §18.6 registry refusals, plus §18.7 F6 (the name) and F9 (no value in the
// message): each refused shape names the document rule.
func TestBrokerDocument_RefusedShapes(t *testing.T) {
	const canaryType = "application/x-canary-7514"
	withMaxLen := docProp(float64(1024), "text/plain")
	withMaxLen["maxLength"] = float64(1024)
	cases := map[string]struct {
		schema map[string]any
		canary string
	}{
		"over the byte cap":                   {obj(map[string]any{"d": docProp(float64(262145), "text/plain")}), "262145"},
		"zero bytes":                          {obj(map[string]any{"d": docProp(float64(0), "text/plain")}), ""},
		"unknown media type":                  {obj(map[string]any{"d": docProp(float64(1024), canaryType)}), canaryType},
		"application/json":                    {obj(map[string]any{"d": docProp(float64(1024), "application/json")}), "application/json"},
		"maxLength set":                       {obj(map[string]any{"d": withMaxLen}), ""},
		"not a string":                        {obj(map[string]any{"d": map[string]any{"type": "object", "x-untrusted-document": map[string]any{"max_bytes": float64(10), "media_type": "text/plain"}}}), ""},
		"in items":                            {obj(map[string]any{"a": map[string]any{"type": "array", "maxItems": float64(2), "items": docProp(float64(1024), "text/plain")}}), ""},
		"in a nested object":                  {obj(map[string]any{"o": obj(map[string]any{"d": docProp(float64(1024), "text/plain")})}), ""},
		"a third document":                    {obj(map[string]any{"a": docProp(float64(10), "text/plain"), "b": docProp(float64(10), "text/plain"), "c": docProp(float64(10), "text/plain")}), ""},
		"over the 512 KiB sum":                {obj(map[string]any{"a": docProp(float64(262144), "text/plain"), "b": docProp(float64(262144), "text/plain"), "c0": map[string]any{"type": "boolean"}}), ""},
		"a bad property name":                 {obj(map[string]any{"Design-Doc": docProp(float64(1024), "text/plain")}), ""},
		"an unknown key":                      {obj(map[string]any{"d": map[string]any{"type": "string", "x-untrusted-document": map[string]any{"max_bytes": float64(10), "media_type": "text/plain", "charset": "latin1"}}}), "latin1"},
		"a declaration that is not a mapping": {obj(map[string]any{"d": map[string]any{"type": "string", "x-untrusted-document": true}}), ""},
	}
	for name, c := range cases {
		err := inputBroker(c.schema).Validate()
		if name == "over the 512 KiB sum" {
			// 2 × 262,144 = 524,288 is exactly the cap: allowed. The sum rule
			// is exercised with a third byte below.
			if err != nil {
				t.Errorf("%s: two documents at the cap were refused: %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), ruleDocument.Text) || !strings.Contains(err.Error(), "rule document") {
			t.Errorf("%s: the refusal does not name the document rule: %v", name, err)
		}
		if c.canary != "" && strings.Contains(err.Error(), c.canary) {
			t.Errorf("%s: the refusal echoes the declaration value %q: %v", name, c.canary, err)
		}
	}
}

// §18.1: the documents of one workflow together carry at most 524,288
// bytes. Unreachable with two documents at the per-document cap, so the
// constant is pinned directly and the walker's sum is checked.
func TestBrokerDocument_TotalCap(t *testing.T) {
	if BrokerDocumentsMax != 2 || BrokerDocumentMaxBytes*BrokerDocumentsMax != BrokerDocumentsTotalMaxBytes { // the rule text says "two"
		t.Fatalf("caps drifted: %d × %d != %d", BrokerDocumentMaxBytes, BrokerDocumentsMax, BrokerDocumentsTotalMaxBytes)
	}
	w := &brokerSchemaWalker{}
	w.docBytes = BrokerDocumentsTotalMaxBytes
	if err := w.addDocument("input_schema.properties.x", BrokerDocument{Property: "x", MaxBytes: 1, MediaType: "text/plain"}); err == nil {
		t.Fatal("a document over the total was accepted")
	}
}

// §18.2: the values a delegate (or a schedule) passes are checked against the
// declaration, and the refusal names the property and the rule, never the
// value.
func TestBrokerDocument_CheckValues(t *testing.T) {
	b := inputBroker(obj(map[string]any{"design": docProp(float64(32), "text/markdown")}))
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := b.CheckDocumentValues(map[string]any{"design": "# fine\nshort"}); err != nil {
		t.Fatalf("a document within bounds was refused: %v", err)
	}
	if err := b.CheckDocumentValues(map[string]any{}); err != nil {
		t.Fatalf("an absent optional document was refused: %v", err)
	}
	const canary = "CANARY-7514"
	bad := map[string]string{
		"over the bound": canary + strings.Repeat("x", 40),
		"a NUL":          canary + "\x00",
		"invalid UTF-8":  canary + "\xff",
	}
	for name, v := range bad {
		err := b.CheckDocumentValues(map[string]any{"design": v})
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), "inputs/design") || !strings.Contains(err.Error(), "document") {
			t.Errorf("%s: the refusal does not name the property and rule: %v", name, err)
		}
		if strings.Contains(err.Error(), canary) {
			t.Errorf("%s: the refusal echoes the value: %v", name, err)
		}
	}
}

// §18.7 F2: the published document rule and the rewritten typed-inputs rule.
func TestBrokerDocument_PublishedRules(t *testing.T) {
	byID := map[string]string{}
	for _, r := range BrokerInputRules() {
		byID[r.ID] = r.Text
	}
	doc := byID["document"]
	for _, want := range []string{"x-untrusted-document", "text/plain", "text/markdown", "text/x-diff", "from 1 to 262,144", "two per workflow", "524,288", "^[a-z][a-z0-9_]{0,31}$"} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document rule lacks %q: %q", want, doc)
		}
	}
	if strings.Contains(doc, "application/json") {
		t.Error("the document rule still names application/json (§18.7 F7)")
	}
	typed := byID["typed_inputs_only"]
	if !strings.Contains(typed, "x-untrusted-document") || !strings.Contains(typed, "never inlined") {
		t.Errorf("typed_inputs_only was not rewritten (§18.7 F2): %q", typed)
	}
}

// §18.7 F6: the document key is not passed to the JSON Schema compiler as
// vocabulary, so the compiled input schema accepts the document string.
func TestBrokerDocument_CompiledSchemaAcceptsTheString(t *testing.T) {
	s, err := CompileBrokerSchema("doc", obj(map[string]any{"design": docProp(float64(1024), "text/plain")}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(map[string]any{"design": "text"}); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

// §18.2: CheckDocumentJSON judges the raw literal before decoding, because
// Go's decoder would silently replace invalid UTF-8 and lone surrogate
// escapes with U+FFFD. Raw bytes are hand-built here: json.Marshal would
// repair the invalid shapes before the call.
func TestBrokerDocument_CheckJSON(t *testing.T) {
	b := inputBroker(obj(map[string]any{"design": docProp(float64(32), "text/markdown")}))
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	invalidByte := append(append([]byte(`{"design":"bad `), 0xff), []byte(`"}`)...)
	cases := []struct {
		name    string
		raw     []byte
		wantErr string // substring of the refusal; "" means it must pass
	}{
		{"a plain document", []byte(`{"design":"# fine"}`), ""},
		{"a plain document with a space after the colon", []byte(`{"design": "# fine"}`), ""},
		{"a valid surrogate pair", []byte(`{"design":"\ud83d\ude00"}`), ""},
		{"an escaped backslash before u is not an escape", []byte(`{"design":"\\ud800"}`), ""},
		{"a non-surrogate escape", []byte(`{"design":"a\nb"}`), ""},
		{"an absent document", []byte(`{}`), ""},
		{"an absent document with other inputs", []byte(`{"topic":"x"}`), ""},
		{"a lone high surrogate", []byte(`{"design":"\ud800"}`), "not valid UTF-8 text"},
		{"a high half followed by a plain character", []byte(`{"design":"\ud800x"}`), "not valid UTF-8 text"},
		{"a high half followed by a non-u escape", []byte(`{"design":"\ud800\n"}`), "not valid UTF-8 text"},
		{"a high half followed by another high half", []byte(`{"design":"\ud800\ud800"}`), "not valid UTF-8 text"},
		{"a lone low surrogate", []byte(`{"design":"\udc00"}`), "not valid UTF-8 text"},
		{"a reversed pair", []byte(`{"design":"\ude00\ud800"}`), "not valid UTF-8 text"},
		{"a truncated escape", []byte(`{"design":"\ud8"}`), ""},
		{"a bare backslash-u", []byte(`{"design":"\u"}`), ""},
		{"a raw invalid UTF-8 byte", invalidByte, "not valid UTF-8 text"},
		{"a number value", []byte(`{"design":42}`), "must be a string of text"},
		{"a null value", []byte(`{"design":null}`), "must be a string of text"},
		{"an array value", []byte(`{"design":["x"]}`), "must be a string of text"},
		{"a boolean value", []byte(`{"design":true}`), "must be a string of text"},
		{"an object value", []byte(`{"design":{}}`), "must be a string of text"},
		{"not JSON", []byte(`not json`), "inputs must be a JSON object"},
		{"a top-level array", []byte(`[]`), "inputs must be a JSON object"},
		{"a top-level string", []byte(`"x"`), "inputs must be a JSON object"},
		{"a top-level number", []byte(`42`), "inputs must be a JSON object"},
		{"a top-level null", []byte(`null`), "inputs must be a JSON object"},
		{"an unterminated object", []byte(`{"design":`), "inputs must be a JSON object"},
		{"over max_bytes through the JSON path", []byte(`{"design":"` + strings.Repeat("x", 33) + `"}`), "above the 32-byte limit"},
		{"a NUL escape through the JSON path", []byte(`{"design":"a\u0000b"}`), "NUL"},
	}
	for _, c := range cases {
		// A truncated \u escape is not valid JSON at all, so the refusal
		// comes from the top-level unmarshal; pin the refusal, not the text.
		if c.name == "a truncated escape" || c.name == "a bare backslash-u" {
			if err := b.CheckDocumentJSON(c.raw); err == nil {
				t.Errorf("%s: accepted", c.name)
			}
			continue
		}
		err := b.CheckDocumentJSON(c.raw)
		if c.wantErr == "" {
			if err != nil {
				t.Errorf("%s: refused: %v", c.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: refusal %q lacks %q", c.name, err, c.wantErr)
		}
		if c.wantErr != "inputs must be a JSON object" && !strings.Contains(err.Error(), "inputs/design") {
			t.Errorf("%s: refusal %q does not name inputs/design", c.name, err)
		}
	}
	// A broker declaring no documents passes any well-formed input.
	bare := inputBroker(obj(map[string]any{"topic": map[string]any{"type": "string"}}))
	if err := bare.CheckDocumentJSON([]byte(`{"topic":"x"}`)); err != nil {
		t.Errorf("a broker with no documents refused inputs: %v", err)
	}
}

// surrogatesPaired directly: the truncated and non-hex shapes never reach
// the scanner through CheckDocumentJSON (the top-level unmarshal refuses
// them first), so they are pinned here.
func TestBrokerDocument_SurrogatesPaired(t *testing.T) {
	cases := map[string]struct {
		lit  string
		want bool
	}{
		"empty literal":                   {`""`, true},
		"plain text":                      {`"abc"`, true},
		"a non-u escape":                  {`"a\nb"`, true},
		"a unicode escape":                {`"\u0041"`, true},
		"an escaped backslash":            {`"\\"`, true},
		"escaped backslash before u":      {`"\\ud800"`, true},
		"a valid pair":                    {`"\ud83d\ude00"`, true},
		"a pair then text":                {`"\ud83d\ude00x"`, true},
		"the boundary pair":               {`"\ud800\udc00"`, true},
		"the top pair":                    {`"\udbff\udfff"`, true},
		"a lone high half":                {`"\ud800"`, false},
		"a lone low half":                 {`"\udc00"`, false},
		"a high half then text":           {`"\ud800x"`, false},
		"a high half then an escape":      {`"\ud800\n"`, false},
		"a high half then a high half":    {`"\ud800\ud800"`, false},
		"a high half then a plain escape": {`"\ud800\u0041"`, false},
		"a reversed pair":                 {`"\ude00\ud800"`, false},
		"a truncated escape":              {`"\ud8"`, false},
		"a bare backslash-u":              {`"\u"`, false},
		"non-hex digits":                  {`"\uZZZZ"`, false},
		"a trailing backslash":            {`"abc\`, false},
		"an escape after a pair":          {`"\ud83d\ude00\ud800"`, false},
	}
	for name, c := range cases {
		if got := surrogatesPaired([]byte(c.lit)); got != c.want {
			t.Errorf("%s: surrogatesPaired(%s) = %v, want %v", name, c.lit, got, c.want)
		}
	}
}

// FuzzSurrogatesPaired checks the hand-written scanner against the Go
// decoder on literals whose UTF-8 is valid and that decode as strings:
// the decoder substitutes U+FFFD for a lone surrogate, and the scanner
// must reject exactly those literals. Explicit U+FFFD encodings (a
// \ufffd escape or the raw bytes) decode to U+FFFD by design and are
// counted independently, so they do not count as substitution.
func FuzzSurrogatesPaired(f *testing.F) {
	for _, seed := range []string{
		`""`, `"abc"`, `"\ud83d\ude00"`, `"\\ud800"`, `"\ud800"`, `"\udc00"`,
		`"\ude00\ud800"`, `"\ud8"`, `"\u"`, `"\uZZZZ"`, `"a\nb"`, `"\ud800\ud800"`,
		`"\ufffd"`, `"é"`, `"😀"`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, lit []byte) {
		if !utf8.Valid(lit) {
			return // raw invalid bytes are CheckDocumentJSON's utf8.Valid check, not the scanner's
		}
		var decoded string
		if err := json.Unmarshal(lit, &decoded); err != nil {
			return // malformed JSON is refused before the scanner runs
		}
		explicit := 0
		for i := 0; i < len(lit); {
			switch {
			case lit[i] == '\\' && i+1 < len(lit) && lit[i+1] == 'u' && i+6 <= len(lit):
				if v, err := jsonHex4(lit[i+2 : i+6]); err == nil && v == 0xFFFD {
					explicit++
				}
				i += 6
			case lit[i] == '\\' && i+1 < len(lit):
				i += 2 // \\ included: the next byte is not an escape start
			case lit[i] == 0xEF && i+3 <= len(lit) && lit[i+1] == 0xBF && lit[i+2] == 0xBD:
				explicit++
				i += 3
			default:
				i++
			}
		}
		substituted := strings.Count(decoded, "\uFFFD") != explicit
		if paired := surrogatesPaired(lit); paired == substituted {
			t.Errorf("surrogatesPaired(%q) = %v, but decoding substituted U+FFFD: %v (decoded %q, explicit %d)",
				lit, paired, substituted, decoded, explicit)
		}
	})
}

func jsonHex4(s []byte) (int, error) {
	if len(s) != 4 {
		return 0, errBadHex
	}
	v := 0
	for _, c := range s {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= int(c - '0')
		case c >= 'a' && c <= 'f':
			v |= int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= int(c-'A') + 10
		default:
			return 0, errBadHex
		}
	}
	return v, nil
}

var errBadHex = errors.New("not a hex digit")

// §18.1: a schedule's fixed inputs obey the document bounds too.
func TestBrokerDocument_ScheduleInputsChecked(t *testing.T) {
	b := inputBroker(obj(map[string]any{"design": docProp(float64(4), "text/plain")}))
	b.Schedule = &BrokerSchedule{Cron: "0 8 * * *", Inputs: map[string]any{"design": "too long"}}
	err := b.Validate()
	if err == nil || !strings.Contains(err.Error(), "inputs/design") {
		t.Fatalf("a schedule's oversize document was accepted: %v", err)
	}
	if strings.Contains(err.Error(), "too long") {
		t.Fatalf("the refusal echoes the value: %v", err)
	}
}
