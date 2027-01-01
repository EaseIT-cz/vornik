package report

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #1433: a public problem report, and the log lines beside it, hold no
// part of a Vornik key, also of one cut short.
func TestReport_VornikKey_1433(t *testing.T) {
	const tail = "Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU" // made up
	line, err := NewLineScrubber("buildhost")
	if err != nil {
		t.Fatal(err)
	}
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	minted, err := apikey.Generate("ops")
	if err != nil {
		t.Fatal(err)
	}
	if got := reKeyShapes.FindString(minted); got != minted {
		t.Errorf("the net over key shapes takes %d of %d characters of a minted key", len(got), len(minted))
	}
	for _, key := range []string{"sk-vornik-ops." + tail, "sk-swarmd-ops-" + tail, "sk-vornik-0123456789ab." + tail[:20],
		"vo_at_" + tail + "v1Wx3Yz5Ab7", "vo_rt_" + tail, "vo_tk_" + tail[:20]} /* #1438 */ {
		if out := scrubberWith(det, "buildhost")("refused " + key + " here"); strings.Contains(out, tail[:20]) || !strings.HasSuffix(out, " here") {
			t.Errorf("the report holds %q", out)
		}
		if out, withheld := line("refused " + key + " here"); !withheld {
			t.Errorf("the line was not withheld: %q", out)
		}
	}
}
