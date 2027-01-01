package ui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// GitHub #1541: 66 places in the console showed a clock time without its zone,
// and a daemon's times are its own zone's on one page and UTC on the next.
func TestTimes1541_EveryClockTimeInATemplateNamesItsZone(t *testing.T) {
	files, err := filepath.Glob("templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	clock := regexp.MustCompile(`\.Format "([^"]*15:04[^"]*)"\}?\}?( UTC)?`)
	times := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range clock.FindAllStringSubmatch(string(b), -1) {
			times++
			if m[1] == "15:04:05.000" { // a trace's offset within one run, whose day and zone its head shows
				continue
			}
			if !strings.Contains(m[1], "MST") && !strings.Contains(m[1], "UTC") && !strings.HasSuffix(m[1], "Z") && m[2] == "" {
				t.Errorf("%s: %q shows a time without its zone; add MST to the layout", f, m[1])
			}
		}
	}
	if times < 60 {
		t.Fatalf("found only %d times", times)
	}
}
