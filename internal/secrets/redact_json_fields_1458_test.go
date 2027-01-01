package secrets

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

const (
	aws1458 = "wJalrXUtnFEMIK7MDENGbPxRfiCYzzzzzzKEYabc"
)

func detector1458(t *testing.T) *MultiDetector {
	t.Helper()
	d, err := NewMultiDetector(Config{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func json1458(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// GitHub #1458: a finished job lost its result when the marker for an AWS key
// or a database address took a JSON quote with it. Every shipped rule, one
// made-up secret each, in the places a secret has in a job's result: the
// redacted text is JSON, the other fields are as they were, the secret is gone.
//
// missed names the shapes the rule does not find today. They are recorded, not
// wanted: a rule that begins to find one fails here and the entry goes.
func TestRedact1458_EveryRuleKeepsTheOtherFields(t *testing.T) {
	d := detector1458(t)
	body := strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASC", 2)
	cases := map[string]struct {
		text   string // as it stands in running text
		label  string // the key it has as a field
		value  string // the field's value; text when empty
		secret string // must be gone; value when empty
		missed string
	}{
		"aws_access_key":    {text: "AKIAQWERTYUIOPASDFGH", label: "aws_access_key_id"},
		"aws_secret_key":    {text: "aws_secret_access_key=" + aws1458, label: "aws_secret_access_key", value: aws1458},
		"aws_session_token": {text: "ASIAQWERTYUIOPASDFGH", label: "aws_session_token"},
		"google_api_key":    {text: "AIza" + strings.Repeat("Ab3dE", 7), label: "google_api_key"},
		"github_pat":        {text: "ghp_" + strings.Repeat("Ab3dE6", 6), label: "github_token"},
		"gitlab_pat":        {text: "glpat-" + strings.Repeat("Ab3d", 5), label: "gitlab_token"},
		"slack_token":       {text: "xoxb-1234567890-abcdef", label: "slack_token"},
		"telegram_bot_token": {
			text: "123456789:A" + strings.Repeat("b", 34), label: "telegram_bot_token"},
		"openai_key":             {text: "sk-" + strings.Repeat("Ab3d", 9), label: "openai_api_key"},
		"anthropic_key":          {text: "sk-ant-" + strings.Repeat("Ab3d", 9), label: "anthropic_api_key"},
		"vornik_api_key":         {text: "sk-vornik-demo." + strings.Repeat("Ab3d", 9), label: "vornik_api_key"},
		"vornik_connector_token": {text: "vo_at_" + strings.Repeat("Ab3d", 11), label: "vornik_connector_token"},
		"private_key_block": {
			text:  "-----BEGIN " + "PRIVATE KEY-----\n" + body + "\n-----END PRIVATE KEY-----",
			label: "private_key", secret: body},
		"private_key_remainder": {
			text:  "[REDACTED:private_key_block]\n" + body + "\n-----END PRIVATE KEY-----",
			label: "private_key", secret: body},
		"jwt": {
			text:  "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlLWZvci10ZXN0cw",
			label: "jwt"},
		"connection_string": {text: "postgres://svc:hunter2hunter2@db.internal/app", label: "dsn", secret: "hunter2hunter2"},
		"generic_kv": {text: "password=hunter2hunter2", label: "password", value: "hunter2hunter2",
			missed: "under its label, nested under its label"},
	}
	for _, p := range DefaultPatterns() {
		if _, ok := cases[p.Name]; !ok {
			t.Errorf("rule %s has no case here", p.Name)
		}
	}
	for rule, c := range cases {
		if c.value == "" {
			c.value = c.text
		}
		if c.secret == "" {
			c.secret = c.value
		}
		type fields = map[string]any
		for shape, body := range map[string]fields{
			"neutral field":          {"note": c.text, "zone": "kept"},
			"under its label":        {c.label: c.value, "zone": "kept"},
			"in a longer string":     {"note": "I set " + c.text + " and \"left\"\n", "zone": "kept"},
			"ends the string":        {"note": "I set " + c.text, "zone": "kept"},
			"nested neutral":         {"out": json1458(t, fields{"note": c.text, "zone": "kept"}), "zone": "kept"},
			"nested under its label": {"out": json1458(t, fields{c.label: c.value, "zone": "kept"}), "zone": "kept"},
			"nested twice": {"out": json1458(t, fields{
				"deep": json1458(t, fields{c.label: c.text, "zone": "kept"}), "zone": "kept"}), "zone": "kept"},
		} {
			t.Run(rule+"/"+shape, func(t *testing.T) {
				text := json1458(t, body)
				found := d.Scan([]byte(text))
				byRule := CountByType(found)[rule] > 0
				if missed := strings.Contains(", "+c.missed+",", ", "+shape+","); byRule == missed {
					t.Fatalf("found by the rule = %v, recorded as missed = %v: %+v", byRule, missed, found)
				}
				got := string(Redact([]byte(text), found))
				if byRule && strings.Contains(got, strings.Trim(json1458(t, c.secret), `"`)) {
					t.Errorf("the secret is still there: %s", got)
				}
				checkFields1458(t, body, got, c.label, "note")
			})
		}
	}
}

// checkFields1458 compares the redacted text with the fields before, also in
// the JSON of a field "out" or "deep", leaving aside the fields named changed.
func checkFields1458(t *testing.T, before map[string]any, text string, changed ...string) {
	t.Helper()
	var after map[string]any
	if err := json.Unmarshal([]byte(text), &after); err != nil {
		t.Fatalf("no JSON after redaction: %v\n%s", err, text)
	}
	if len(after) != len(before) {
		t.Errorf("fields = %v, before %v", after, before)
	}
fields:
	for k, v := range before {
		for _, c := range changed {
			if k == c {
				if _, ok := after[k]; !ok {
					t.Errorf("field %q is gone: %s", k, text)
				}
				continue fields
			}
		}
		if k == "out" || k == "deep" {
			var inner map[string]any
			if err := json.Unmarshal([]byte(v.(string)), &inner); err != nil {
				t.Fatal(err)
			}
			s, _ := after[k].(string)
			checkFields1458(t, inner, s, changed...)
			continue
		}
		if !reflect.DeepEqual(after[k], v) {
			t.Errorf("field %q = %v, before %v", k, after[k], v)
		}
	}
}

// What the two rules match beyond one field. In doubt a part is replaced: only
// the names of fields, and a value that merely names the AWS secret, stay.
func TestRedact1458_MatchOverSeveralFields(t *testing.T) {
	d := detector1458(t)
	const conn, awsMark = "[REDACTED:connection_string]", "[REDACTED:aws_secret_key]"
	for name, tc := range map[string]struct{ text, want string }{
		"address without a password, then an address with one": {
			`{"a":"redis://cache","b":"u:x@y.test"}`, `{"a":"` + conn + `","b":"` + conn + `y.test"}`},
		"the same over an object's end and a number": {
			`{"a":{"x":"redis://cache"},"port":6379,"b":"u:x@y.test"}`,
			`{"a":{"x":"` + conn + `"},"port":6379,"b":"` + conn + `y.test"}`},
		"a password in the first field": {
			`{"a":"redis://u:hunter2","b":"x@y"}`, `{"a":"` + conn + `","b":"` + conn + `y"}`},
		"an address as a key": {
			`{"redis://u:hunter2":"x@y"}`, `{"` + conn + `":"` + conn + `y"}`},
		"a password in a field between": {
			`{"a":"redis://u","b":"hunter2","c":"x@y"}`, `{"a":"` + conn + `","b":"` + conn + `","c":"` + conn + `y"}`},
		"a key that is no field name": {
			`{"a":"redis://u","tok:hunter2":"x@y"}`, `{"a":"` + conn + `","` + conn + `":"` + conn + `y"}`},
		"over the end of nested JSON": {
			`{"o":"{\"a\":\"redis://cache\"}","b":"u:x@y"}`, `{"o":"{\"a\":\"` + conn + `\"}","b":"` + conn + `y"}`},
		"quotes written as \\u0022": {
			`{"o":"{\u0022aws_secret\u0022:\u0022` + aws1458 + `\u0022}"}`, `{"o":"{\u0022aws_secret\u0022:\u0022` + awsMark + `\u0022}"}`},
		"an escaped quote in a password is no field's end": {
			`{"a":"redis://u:hun\"ter2@y"}`, `{"a":"` + conn + `y"}`},
		"the AWS secret is a key": {
			`{"aws_secret_` + aws1458 + `":"v"}`, `{"` + awsMark + `":"v"}`},
		"the label is a value": {
			`{"name":"aws_secret","v":"` + aws1458 + `"}`, `{"name":"aws_secret","v":"` + awsMark + `"}`},
		"the label is two fields": {
			`{"vendor":"aws","secret":"` + aws1458 + `"}`, `{"vendor":"aws","secret":"` + awsMark + `"}`},
		"another value between the label's words": {
			`{"aws":"hunter2","secret":"` + aws1458 + `"}`, `{"aws":"` + awsMark + `","secret":"` + awsMark + `"}`},
		"space before the colon": {
			"{\"aws_secret\" :\n\"redis://u:hunter2\",\"b\":\"x@y\"}", "{\"aws_secret\" :\n\"" + conn + "\",\"b\":\"" + conn + "y\"}"},
	} {
		t.Run(name, func(t *testing.T) {
			got := string(Redact([]byte(tc.text), d.Scan([]byte(tc.text))))
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("no JSON: %s", got)
			}
		})
	}
}

// Findings joined before Redact sees them (the forge review does that) no
// longer say what is in the span, so none of it stays.
func TestRedact1458_JoinedFindingsAreReplacedWhole(t *testing.T) {
	const slack = "xoxb-abcdefghij" // letters only: by itself it could be a label
	text := `{"note":"aws ` + slack + `","secret":"` + aws1458 + `"}`
	found := MergeOverlaps(detector1458(t).Scan([]byte(text)))
	if len(found) != 1 || found[0].Type != typeAWSSecretKey || !found[0].joined {
		t.Fatalf("the AWS match does not hold the other token: %+v", found)
	}
	got := string(Redact([]byte(text), found))
	if strings.Contains(got, slack) || strings.Contains(got, aws1458) {
		t.Errorf("a secret is still there: %s", got)
	}
}

// Text that is no JSON is redacted as before, quotes included.
func TestRedact1458_PlainTextIsAsBefore(t *testing.T) {
	d := detector1458(t)
	const conn, awsMark = "[REDACTED:connection_string]", "[REDACTED:aws_secret_key]"
	for text, want := range map[string]string{
		`AWS_SECRET_ACCESS_KEY="` + aws1458 + `"` + "\nB=1": awsMark + "\nB=1",
		`export AWS_SECRET_ACCESS_KEY='` + aws1458 + `'`:    "export " + awsMark,
		`psql "postgres://u:pa"ss,}@db/app" -c x`:           `psql "` + conn + `db/app" -c x`,
		`curl -d {"dsn":"redis://u:hunter2@h"} x`:           `curl -d {"dsn":"` + conn + `h"} x`,
		`{"aws_secret":"` + aws1458 + `","cut":"of`:         `{"` + awsMark + `,"cut":"of`,
	} {
		if got := string(Redact([]byte(text), d.Scan([]byte(text)))); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// Allowlists, samples and scan-history use the match: #1458 leaves it alone.
func TestScan1458_MatchIsUnchanged(t *testing.T) {
	text := `{"aws_secret_access_key":"` + aws1458 + `","region":"x"}`
	found := detector1458(t).Scan([]byte(text))
	want := `aws_secret_access_key":"` + aws1458 + `"`
	if len(found) != 1 || found[0].Match != want || text[found[0].Start:found[0].End] != want {
		t.Errorf("findings = %+v, want the match %s", found, want)
	}
}

// Made-up bodies from the pieces the two rules look for, nested up to three
// deep: whatever they match, the text stays JSON.
func TestRedact1458_RandomBodiesStayJSON(t *testing.T) {
	d := detector1458(t)
	rng := rand.New(rand.NewPCG(1458, 1))
	pieces := []string{"aws", "secret", "sk", "_key", "redis://", "u:", "x@y", "hunter2", ":", "@", "\"", "\\", "\n", "é", "😀", "<", aws1458}
	word := func() string {
		var b strings.Builder
		for range rng.IntN(4) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		return b.String()
	}
	var body func(depth int) any
	body = func(depth int) any {
		switch n := rng.IntN(8); {
		case n == 0:
			return rng.IntN(100)
		case n == 1:
			return nil
		case n <= 3 && depth > 0:
			return []any{body(depth - 1), body(depth - 1)}
		case n <= 5 && depth > 0:
			return map[string]any{word(): body(depth - 1), word(): body(depth - 1)}
		case n == 6 && depth > 0:
			return json1458(t, body(depth-1))
		}
		return word()
	}
	cut := 0
	for range 20000 {
		text := []byte(json1458(t, map[string]any{word(): body(3), word(): body(3), word(): body(3)}))
		found := d.Scan(text)
		got := Redact(text, found)
		if !json.Valid(got) {
			t.Fatalf("no JSON after redaction:\n%s\n%s", text, got)
		}
		for _, f := range found {
			if crossesFields[f.Type] && len(withinFields(text, []Finding{f})) > 1 {
				cut++
			}
		}
	}
	if cut < 100 {
		t.Errorf("only %d matches ran over several fields: the bodies test nothing", cut)
	}
}
