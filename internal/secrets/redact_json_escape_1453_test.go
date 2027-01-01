package secrets

import (
	"encoding/json"
	"strings"
	"testing"
)

// On 2026-12-26 two finished jobs lost their results: PostgreSQL refused them
// as "invalid input syntax for type json". In JSON a line break is written \n,
// the entropy rule took its n for the first letter of the long word after it,
// and the marker left "\[REDACTED:entropy]", which is no JSON escape. The
// mission was told "Error" for a job that had succeeded (GitHub #1453).
func TestRedact1453_KeepsJSONEscapes(t *testing.T) {
	d, err := NewMultiDetector(Config{})
	if err != nil {
		t.Fatal(err)
	}
	const word = "kX9pQ7zLm2Rt5Vw8Yc1aB3dE4fG6hJ0sU-Nq_TiOoWe7"
	for name, before := range map[string]string{
		"line break": "a\n", "tab": "a\t", "return": "a\r", "form feed": "a\f", "backspace": "a\b",
		"quote": `a"`, "backslash": `a\`, "backslash and n": `a\n`, "less-than": "a<", "control": "a\x01", "none": "a ",
	} {
		t.Run(name, func(t *testing.T) {
			inner, err := json.Marshal(map[string]string{"text": before + word + "\nend"})
			if err != nil {
				t.Fatal(err)
			}
			// The same body as a string in another one, as a tool result holds it.
			outer, err := json.Marshal(map[string]string{"body": string(inner)})
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]string
			for _, body := range [][]byte{inner, outer} {
				red := Redact(body, d.Scan(body))
				if strings.Contains(string(red), word[5:]) {
					t.Fatalf("the word is still there: %s", red)
				}
				if err := json.Unmarshal(red, &got); err != nil {
					t.Fatalf("no JSON after redaction: %v\n%s", err, red)
				}
			}
			if err := json.Unmarshal([]byte(got["body"]), &got); err != nil {
				t.Fatalf("the inner body is no JSON after redaction: %v\n%s", err, got["body"])
			}
			if want := before + "[REDACTED:entropy]\nend"; got["text"] != want {
				t.Errorf("text = %q, want %q", got["text"], want)
			}
		})
	}
}
