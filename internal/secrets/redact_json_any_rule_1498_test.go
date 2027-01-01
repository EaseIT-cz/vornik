package secrets

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
)

func detector1498(t *testing.T, rules ...string) *MultiDetector {
	t.Helper()
	var custom []Pattern
	for _, r := range rules {
		custom = append(custom, Pattern{Name: "own", Regex: r})
	}
	d, err := NewMultiDetector(Config{Patterns: EffectivePatterns(nil, custom)})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// GitHub #1498: a secret that is a number, and an operator's own rule that takes
// a quotation mark or half an escape with it, left a text that is no JSON, which
// PostgreSQL refuses. The secret must go in every case.
func TestRedact1498_StaysJSONForEveryRule(t *testing.T) {
	const card, own = "4111111111111111", "[REDACTED:own]"
	digits := strings.Repeat("1234567890", 4)
	for name, tc := range map[string]struct{ rule, text, want string }{
		"AWS-shaped number": {`never`, `{"aws_secret":` + digits + `,"b":1}`, `{"aws_secret":"[REDACTED:aws_secret_key]","b":1}`},
		"AWS-shaped number, nested": {`never`, `{"o":"{\"aws_secret\":` + digits + `}"}`,
			`{"o":"{\"aws_secret\":\"[REDACTED:aws_secret_key]\"}"}`},
		"card number":            {`\b4[0-9]{15}\b`, `{"card":` + card + `,"b":[1,2]}`, `{"card":"` + own + `","b":[1,2]}`},
		"card number in a list":  {`\b4[0-9]{15}\b`, `[1,` + card + `]`, `[1,"` + own + `"]`},
		"part of a number":       {`4[0-9]{15}`, `{"card":99` + card + `.5}`, `{"card":"` + own + `"}`},
		"nested twice":           {`\b4[0-9]{15}\b`, json1458(t, []any{json1458(t, []any{json1458(t, map[string]any{"c": 4111111111111111})})}), json1458(t, []any{json1458(t, []any{json1458(t, map[string]any{"c": own})})})},
		"both quotes":            {`"pin-[0-9]+"`, `{"a":"pin-1234","b":"x"}`, `{"a":"` + own + `","b":"x"}`},
		"opening quote":          {`"pin-[0-9]+`, `{"a":"pin-1234","b":"x"}`, `{"a":"` + own + `","b":"x"}`},
		"name and value":         {`"pin":"[0-9]+",`, `{"pin":"1234","b":"x"}`, `{"` + own + `":"` + own + `","b":"x"}`},
		"name and number":        {`"pin":[0-9]+`, `{"pin":1234,"b":"x"}`, `{"` + own + `":"` + own + `","b":"x"}`},
		"escaped quotes":         {`"pin-[0-9]+.?"`, `{"a":"say \"pin-1234\" now"}`, `{"a":"say \"` + own + ` now"}`},
		"ends in half an escape": {`pin-[0-9]+.`, `{"a":"pin-1234\"rest"}`, `{"a":"` + own + `rest"}`},
		"ends in \\u":            {`pin-[0-9]+.{3}`, `{"a":"pin-1234\u003crest"}`, `{"a":"` + own + `rest"}`},
		"begins in \\u":          {`[0-9]{2}cpin-[0-9]+`, `{"a":"\u003cpin-1234"}`, `{"a":"\u003c` + own + `"}`},
		"no JSON is as before":   {`"pin-[0-9]+"`, `set "pin-1234" now`, `set ` + own + ` now`},
	} {
		t.Run(name, func(t *testing.T) {
			got := string(Redact([]byte(tc.text), detector1498(t, tc.rule).Scan([]byte(tc.text))))
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
			if json.Valid([]byte(tc.text)) && !json.Valid([]byte(got)) {
				t.Errorf("no JSON: %s", got)
			}
		})
	}
}

// Whatever range a rule reports in a JSON text, the result is JSON and holds no
// character of a string or number the range covered.
func TestRedact1498_AnyRangeStaysJSON(t *testing.T) {
	rng := rand.New(rand.NewPCG(1498, 1))
	inner := json1458(t, map[string]any{"é\"k": "QQQQ\\\n\"QQ<", "n": 7777, "deep": json1458(t, []any{"QQ\"Q", 777, nil, true})})
	text := []byte(json1458(t, map[string]any{"s": "QQ\\Q\"<\x01QQ", "n": -77.5e7, "o": inner, "e": "", "l": []any{true, nil, "QQ"}}))
	secret := func(b []byte) int { return strings.Count(string(b), "Q") + strings.Count(string(b), "7") }
	for range 50000 {
		a := rng.IntN(len(text))
		f := Finding{Type: "own", Start: a, End: a + 1 + rng.IntN(len(text)-a)}
		found := []Finding{f}
		if rng.IntN(2) == 0 {
			b := rng.IntN(len(text))
			found = append(found, Finding{Type: "two", Start: b, End: b + 1 + rng.IntN(len(text)-b)})
		}
		got := Redact(text, found)
		if !json.Valid(got) {
			t.Fatalf("no JSON after %+v:\n%s\n%s", found, text, got)
		}
		if len(found) == 1 && secret(got) > secret(text)-secret(text[f.Start:f.End]) {
			t.Fatalf("a covered character stayed after %q:\n%s\n%s", text[f.Start:f.End], text, got)
		}
	}
}

// GitHub #1498: in 4 of 53,874 recorded prompts of one installation the AWS rule
// found "aws…sk" by chance inside a picture in base64 and cut 40 characters.
func TestScan1498_AWSRuleInLongEncodedText(t *testing.T) {
	d, err := NewMultiDetector(Config{EntropyDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	blob := strings.Repeat("Zm9v", 40) + "aWSx1sKq" + strings.Repeat("QmFy", 60)
	for _, text := range []string{blob, `{"image":"data:image/png;base64,` + blob + `="}`} {
		if found := d.Scan([]byte(text)); len(found) != 0 {
			t.Errorf("a chance match in a picture is a finding: %+v", found)
		}
	}

	// Every real form is still found, also right beside or inside such a text.
	for _, secret := range []string{
		"aws_secret_access_key=" + aws1458, "awsSecretAccessKey" + aws1458, "awsSecretKey=" + aws1458,
		`"aws_sk":"` + aws1458 + `"`, "aws sk " + aws1458, "awssk=" + aws1458, "aws-sk/" + aws1458, "AWSSK" + aws1458,
	} {
		texts := []string{secret, "key: " + secret + " end", blob + " " + secret, secret + "\n" + blob, `{"i":"` + blob + `","k":"` + strings.ReplaceAll(secret, `"`, `\"`) + `"}`}
		if secret != "AWSSK"+aws1458 { // without any separator only the length tells it from a picture
			texts = append(texts, blob+secret+blob)
		}
		for _, text := range texts {
			if got := string(Redact([]byte(text), d.Scan([]byte(text)))); strings.Contains(got, aws1458) {
				t.Errorf("a real secret stays: %s", got)
			}
		}
	}
}
