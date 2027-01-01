package secrets

import (
	"math/rand"
	"strings"
	"testing"
)

// GitHub #1609 (production, draft #1608 of 2026-12-28 and four of the nine drafts
// of 2026-12-29): the entropy rule took a long Go test name for a random secret,
// so a draft said that `[REDACTED:entropy]` failed.

func scan1609(t *testing.T, text string) []string {
	t.Helper()
	d, err := NewMultiDetector(Config{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range d.Scan([]byte(text)) {
		out = append(out, f.Type+":"+f.Match)
	}
	return out
}

func TestGoTestName1609_IsNotASecret(t *testing.T) {
	for _, name := range []string{
		"TestKeyBudget1125_WhoamiAndCatalogReportSpendAndRemaining",
		"TestAgentQueryAPI_G6B_WildcardMatchesExactlyOneSegment",
		"TestMigrateCE726_ImportReplacesAnUntouchedDefaultAndKeepsAnEdit",
		"BenchmarkRedact_AWholeTranscriptOfMissionStepsWithVeryLongKeys",
	} {
		if shannonEntropy([]byte(name)) < 4.5 {
			t.Errorf("%s is no test of the rule: its entropy is low", name)
		}
		if got := scan1609(t, "`"+name+"` failed at HEAD."); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestGoTestName1609_ASecretBesideOrInsideOneIsFound(t *testing.T) {
	const key = "q7Rk2VbX9sLw4TnZ8pHc3YdM6gJf1AeU5oQi0BxC"
	for _, text := range []string{
		"TestWizardChat1639_ServerErrorRestoresTheTextInABrowser failed with " + key,
		"TestWizardChat1639_" + key,
		"TestTheKey" + key,
		"TestTheKey_q7Rk2Vb_X9sLw4T_nZ8pHc3_YdM6gJf_1AeU5oQ_i0BxC4k",
		"Test" + key,
		"/internal/service/webhooks/" + key,
		"https://docs.vornik.io/" + key,
		"TestTheKey=" + key,
	} {
		want := key
		if !strings.Contains(text, key) {
			want = text // the key in parts
		}
		if got := strings.Join(scan1609(t, text), " "); !strings.Contains(got, want) {
			t.Errorf("%q: the key was not found: %q", text, got)
		}
	}
}

// Of random keys put right behind the start of a test name, fewer than 1 in 100
// may pass (measured: 0.3%). The seed is fixed.
func TestGoTestName1609_RandomKeysDoNotReadAsWords(t *testing.T) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	r := rand.New(rand.NewSource(1609)) //nolint:gosec // a repeatable sample, not a secret
	passed := 0
	for range 20000 {
		key := []byte("TestTheKey_")
		for range 40 {
			key = append(key, alphabet[r.Intn(len(alphabet))])
		}
		if goTestName(key) {
			passed++
		}
	}
	if passed >= 200 {
		t.Errorf("%d of 20000 random keys pass as test names", passed)
	}
	t.Logf("%d of 20000 passed", passed)
}
