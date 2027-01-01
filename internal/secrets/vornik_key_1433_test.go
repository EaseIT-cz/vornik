package secrets

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/apikey"
)

// GitHub #1433: the default patterns knew other providers' keys and not
// Vornik's own, so a stored or printed one passed every checkpoint.

const vornikKeyMark = "[REDACTED:vornik_api_key]"

// vornikTail1433 is made up: 32 characters, as apikey.Generate encodes them.
const vornikTail1433 = "Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU"

func scrub1433(t *testing.T, body string) string {
	t.Helper()
	return string(Redact([]byte(body), newDefaultDetector(t).Scan([]byte(body))))
}

// A key as the daemon mints it today, so a change of the format fails here.
func TestVornikKey_EveryMintedKeyIsRedacted_1433(t *testing.T) {
	for range 300 { // the tail may begin or end with a dash or an underscore
		key, err := apikey.Generate("my-project_2")
		if err != nil {
			t.Fatal(err)
		}
		if got := scrub1433(t, "use "+key+", please"); got != "use "+vornikKeyMark+", please" {
			t.Fatalf("a minted key left %d characters", len(got))
		}
	}
}

func TestVornikKey_IsRedacted_1433(t *testing.T) {
	if len(vornikTail1433) != 32 {
		t.Fatalf("the sample's tail has %d characters, want 32", len(vornikTail1433))
	}
	const key = "sk-vornik-0123456789ab." + vornikTail1433
	for name, tc := range map[string]struct{ body, want string }{
		"project id, one word":       {"use sk-vornik-ops." + vornikTail1433 + " now", "use " + vornikKeyMark + " now"},
		"project id, all characters": {"use sk-vornik-My-proj_2." + vornikTail1433 + " now", "use " + vornikKeyMark + " now"},
		"old prefix, dot":            {"use sk-swarmd-my-proj_2." + vornikTail1433 + " now", "use " + vornikKeyMark + " now"},
		"old prefix, first form":     {"use sk-swarmd-ops-" + vornikTail1433 + " now", "use " + vornikKeyMark + " now"},
		"tail ends with a dash":      {"use sk-vornik-ops." + vornikTail1433[:31] + "- now", "use " + vornikKeyMark + " now"},
		"header":                     {"Authorization: Bearer " + key + "\r\n", "Authorization: Bearer " + vornikKeyMark + "\r\n"},
		"query":                      {"GET /x?k=" + key + "&y=1", "GET /x?k=" + vornikKeyMark + "&y=1"},
		"end of a sentence":          {"It is " + key + ". Keep it.", "It is " + vornikKeyMark + ". Keep it."},
		"two keys":                   {key + "," + key, vornikKeyMark + "," + vornikKeyMark},
		"map key in YAML":            {"  " + key + ": ops", "  " + vornikKeyMark + ": ops"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := scrub1433(t, tc.body); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// In JSON text a line break before the key is \n, whose n touches the key.
func TestVornikKey_InJSONText_1433(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"out": "the key:\nsk-vornik-ops." + vornikTail1433 + "\nend"})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]string
	if err := json.Unmarshal([]byte(scrub1433(t, string(raw))), &back); err != nil {
		t.Fatalf("redaction broke the JSON: %v", err)
	}
	if want := "the key:\n" + vornikKeyMark + "\nend"; back["out"] != want {
		t.Errorf("got %q, want %q", back["out"], want)
	}
}

// The console shows the first characters of a key on purpose, and the
// documents show placeholders.
func TestVornikKey_LookAlikesAreKept_1433(t *testing.T) {
	key, err := apikey.Generate("ops")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"display prefix":        "key " + apikey.DisplayPrefix(key) + " was used today",
		"documents":             "a companion key (sk-vornik-…) goes here",
		"documents, long form":  "a new sk-vornik-<project>.<random> token",
		"three dots":            "export KEY=sk-vornik-... # yours",
		"old name in documents": "allowed: sk-swarmd-admin-1 and sk-swarmd-* keys",
		"tail of 31":            "use sk-vornik-ops." + vornikTail1433[:31] + " now",
		"no project":            "use sk-vornik-." + vornikTail1433[:20] + " now",
	} {
		t.Run(name, func(t *testing.T) {
			if got := scrub1433(t, body); got != body {
				t.Errorf("got  %q\nwant %q", got, body)
			}
		})
	}
}

func TestVornikKey_IsAStrongPatternWithASwitch_1433(t *testing.T) {
	names := func(ps []Pattern) (out []string) {
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return out
	}
	if got := strings.Join(names(StrongPatterns(DefaultPatterns())), " "); !strings.Contains(got, "vornik_api_key") {
		t.Errorf("not among the strong patterns: %s", got)
	}
	if got := strings.Join(names(EffectivePatterns([]string{"vornik_api_key"}, nil)), " "); strings.Contains(got, "vornik_api_key") {
		t.Errorf("patterns.disable did not turn it off: %s", got)
	}
}
