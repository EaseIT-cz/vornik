package ui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// tint1541 finds a fill of a dark step that also applies in the light theme.
var tint1541 = regexp.MustCompile("(^|[\\s\"'`}])bg-(rose|red|amber|yellow|emerald|green|blue|sky|violet|purple|indigo|orange|cyan|teal)-9[05]0")

// lightText1541 finds text that is light in the light theme too.
var lightText1541 = regexp.MustCompile("(^|[\\s\"'`}])text-(rose|red|amber|yellow|emerald|green|blue|sky|violet|purple)-([1-5]00|50)\\b")

// GitHub #1541: in the light theme an error box or a badge with bg-rose-900/40
// was dark text on a mid-dark tint, about 3:1. The stylesheet paints such a fill
// with a light tint there, which the text on it must not be light for.
func TestDarkTints1541_AreLightInTheLightTheme(t *testing.T) {
	css, err := os.ReadFile("static/tailwind.css")
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	gofiles, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile("\"[^\"\\n]*\"|'[^'\\n]*'")
	uses := 0
	for _, f := range append(files, gofiles...) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, class := range literal.FindAllString(string(raw), -1) {
			m := tint1541.FindStringSubmatch(class)
			if m == nil {
				continue
			}
			uses++
			if !regexp.MustCompile(`html:not\(\[data-theme="?dark"?\]\) :is\([^{]*\[class\*=" bg-` + m[2] + `-9"\]`).Match(css) {
				t.Errorf("%s: %s has no light-theme tint in tailwind/input.css", f, m[0])
			}
			if strings.Count(class, "bg-") == 1 && lightText1541.MatchString(class) {
				t.Errorf("%s: light text on a tint that is light in the light theme: %s", f, class)
			}
		}
	}
	if uses < 100 {
		t.Fatalf("found %d dark tints; the pattern no longer reads the templates", uses)
	}
	ramp := themeTokens(t, partials(t), statusRampHeader)
	for _, fam := range []string{"danger", "warn", "ok"} {
		for _, step := range []string{"600", "700", "800"} {
			if c := contrast(ramp[fam+"-"+step], ramp[fam+"-50"]); c < 4.5 {
				t.Errorf("%s-%s text on the light tint is %.2f:1, want 4.5", fam, step, c)
			}
		}
	}
}
