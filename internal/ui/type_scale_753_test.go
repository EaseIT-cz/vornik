package ui

// Design system v2 part B (https://docs.vornik.io
// §12.2 B, #753): the console uses five type steps and nothing smaller than
// 13px. Before #753, 2,443 of 3,606 sized uses (68%) were 12px or smaller,
// including 764 arbitrary 9-11px classes.

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// arbitraryTextSize matches a Tailwind arbitrary font size such as
// text-[11px] or text-[0.7rem]. Colour arbitraries (text-[#fff]) do not match.
var arbitraryTextSize = regexp.MustCompile(`text-\[[0-9.]+(px|rem|em)\]`)

// typeScaleEmitters are the files whose class literals reach the console
// stylesheet: the Tailwind content globs in internal/ui/tailwind/tailwind.config.js.
// input.css is read too: its @apply rules held two 11px sizes until #1102.
func typeScaleEmitters(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, glob := range []string{"templates/*.html", "static/console.js", "tailwind/input.css", "*.go", "../api/setup_handlers.go", "../api/setup_profile_offer_880.go"} {
		m, err := filepath.Glob(glob)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range m {
			if !strings.HasSuffix(f, "_test.go") {
				files = append(files, f)
			}
		}
	}
	return files
}

func TestTypeScale_NoArbitraryTextSizes_753(t *testing.T) {
	files := typeScaleEmitters(t)
	found := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range arbitraryTextSize.FindAllString(string(raw), -1) {
			found++
			if found <= 10 {
				t.Errorf("%s uses %s; use a named step (text-xs is the 13px caption)", f, m)
			}
		}
	}
	t.Logf("examined %d class-emitting files; %d arbitrary text sizes", len(files), found)
	if found > 10 {
		t.Errorf("... and %d more arbitrary text sizes", found-10)
	}
	// A glob that stops matching (a moved directory) must not turn this
	// scan vacuous: 246 files matched when #753 shipped.
	if len(files) < 200 {
		t.Errorf("examined only %d class-emitting files; the globs no longer match the console", len(files))
	}
}

// offScaleTextSize matches Tailwind's sizes above the scale (text-5xl to
// text-9xl, 48px and up), which the config leaves at Tailwind's defaults.
var offScaleTextSize = regexp.MustCompile(`\btext-[5-9]xl\b`)

// TestTypeScale_NoOffScaleSizes_753: none was used when #753 shipped; a new
// one would sit outside the five steps.
func TestTypeScale_NoOffScaleSizes_753(t *testing.T) {
	for _, f := range typeScaleEmitters(t) {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := offScaleTextSize.FindString(string(raw)); m != "" {
			t.Errorf("%s uses %s; the largest step is title-l (text-3xl)", f, m)
		}
	}
}

// TestTypeScale_NamedStepsAreTheScale_753 pins the compiled stylesheet's
// named sizes to the five steps (caption 13/18, body 15/22, title-s 18/26,
// title-m 24/32, title-l 32/40).
func TestTypeScale_NamedStepsAreTheScale_753(t *testing.T) {
	raw, err := os.ReadFile("static/tailwind.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	want := map[string]string{
		"text-xs":   "font-size:13px;line-height:18px",
		"text-sm":   "font-size:15px;line-height:22px",
		"text-base": "font-size:15px;line-height:22px",
		"text-lg":   "font-size:18px;line-height:26px",
		"text-xl":   "font-size:18px;line-height:26px",
		"text-2xl":  "font-size:24px;line-height:32px",
		"text-3xl":  "font-size:32px;line-height:40px",
		"text-4xl":  "font-size:32px;line-height:40px",
	}
	// Tailwind merges equal rules into one selector list
	// (.text-3xl,.text-4xl{…}), so match the class inside a list.
	for class, decl := range want {
		re := regexp.MustCompile(`(^|[,}])[^{}]*\.` + regexp.QuoteMeta(class) + `(,[^{}]*)?\{` + regexp.QuoteMeta(decl) + `\}`)
		if !re.MatchString(css) {
			t.Errorf("static/tailwind.css lacks .%s{%s} (run make ui-css after the config change)", class, decl)
		}
	}
}

// handWrittenTypeFiles are the files that can set a font size outside the
// Tailwind classes: every template (the approvals app's too), every script
// of ours, the stylesheet source, and the Go files that write markup.
func handWrittenTypeFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, src := range []struct {
		glob string
		min  int // a glob that stops matching must not make the scan vacuous
	}{
		{"templates/*.html", 100},
		{"../approverdevice/templates/*.html", 5},
		{"static/*.js", 5},
		{"tailwind/input.css", 1},
		{"*.go", 50},
	} {
		m, err := filepath.Glob(src.glob)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range m {
			if strings.HasSuffix(f, "_test.go") || strings.Contains(filepath.Base(f), "htmx") {
				continue // tests, and the vendored library
			}
			files = append(files, f)
			n++
		}
		if n < src.min {
			t.Errorf("%s matched %d files, want at least %d; the glob no longer matches the console", src.glob, n, src.min)
		}
	}
	return files
}

// fontSizeDecls find a hand-written size in each form the console uses: a
// declaration (font-size: 13px, .style.fontSize = '13px'), an SVG attribute
// (font-size="13", setAttribute('font-size','13')), where a bare number is
// px, and the font shorthand (font: 600 15px/22px …).
var fontSizeDecls = []*regexp.Regexp{
	regexp.MustCompile(`font-?[sS]ize['"]?\s*[:=,]\s*['"]?([0-9]*\.?[0-9]+)(px|rem|em|%|pt)?`),
	regexp.MustCompile(`\bfont:\s*(?:[a-z0-9]+\s+)*?([0-9]*\.?[0-9]+)(px|rem|em|%|pt)`),
}

// TestTypeScale_HandWrittenCSSFloor_753 refuses a hand-written font size
// below 13px. A size relative to its parent (em, %) or in points is refused
// outright: the floor cannot be checked. Until #1102 it read font-size
// declarations in the templates and console.js only and skipped
// project_detail.html, and so missed that page's 10px graph labels and the
// 12px labels of a table shown as cards (tailwind/input.css).
func TestTypeScale_HandWrittenCSSFloor_753(t *testing.T) {
	files := handWrittenTypeFiles(t)
	examined := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range fontSizeDecls {
			for _, m := range decl.FindAllStringSubmatch(string(raw), -1) {
				examined++
				v, err := strconv.ParseFloat(m[1], 64)
				if err != nil {
					t.Fatal(err)
				}
				switch m[2] {
				case "em", "%", "pt":
					t.Errorf("%s sets %s; use px or rem so the 13px floor can be checked", f, m[0])
					continue
				case "rem":
					v *= 16
				}
				if v < 13 {
					t.Errorf("%s sets %s (%.1fpx); the floor is 13px", f, m[0], v)
				}
			}
		}
	}
	t.Logf("examined %d hand-written font sizes in %d files", examined, len(files))
	if examined < 40 {
		t.Errorf("examined only %d hand-written font sizes; 43 existed when #1102 shipped", examined)
	}
}

// openTag is one opening tag of a template: its name, its attributes, and
// the text up to the next tag.
type openTag struct {
	name, attrs, text string
	line              int
}

// openTags reads a template's opening tags. A > inside a quoted attribute or
// a template action ({{if gt .N 0}}) does not end the tag.
func openTags(src string) []openTag {
	name := regexp.MustCompile(`^<([a-zA-Z][a-zA-Z0-9]*)`)
	var tags []openTag
	for i := 0; i < len(src); i++ {
		if src[i] != '<' {
			continue
		}
		m := name.FindStringSubmatch(src[i:min(i+30, len(src))])
		if m == nil {
			continue
		}
		start, quoted := i+len(m[0]), false
		j := start
		for ; j < len(src) && (quoted || src[j] != '>'); j++ {
			if strings.HasPrefix(src[j:], "{{") {
				if end := strings.Index(src[j:], "}}"); end > 0 {
					j += end + 1
				}
				continue
			}
			if src[j] == '"' {
				quoted = !quoted
			}
		}
		if j >= len(src) {
			break
		}
		text, _, _ := strings.Cut(src[j+1:], "<")
		tags = append(tags, openTag{strings.ToLower(m[1]), src[start:j], text, 1 + strings.Count(src[:i], "\n")})
	}
	return tags
}

// TestTypeScale_CapsLabels_1102 holds every template to the operator's
// decision "Scale + caps labels" (ui-phone-first-design.md, amended
// 2026-12-23): a section title reads in sentence case; capitals are for a
// small label (a table header, a field or figure's label, a badge), at the
// caption step. It cannot tell a plain div that titles a section from one
// that labels a figure, except in a card's title bar: write a section title
// as a heading.
func TestTypeScale_CapsLabels_1102(t *testing.T) {
	var (
		title    = regexp.MustCompile(`^(h[1-6]|summary)$`)
		table    = regexp.MustCompile(`^(table|thead|tbody|tr|th|td)$`)
		caps     = regexp.MustCompile(`\buppercase\b`)
		tracked  = regexp.MustCompile(`\btracking-(wide|wider|widest)\b`)
		typed    = regexp.MustCompile(`^\s*[A-Z][A-Z ]{3,}\s*$`)
		bigger   = regexp.MustCompile(`\btext-(sm|base|lg|xl|[2-9]xl)\b`)
		titleBar = regexp.MustCompile(`\bborder-b\b`)
	)
	files := 0
	titles, labels := 0, 0
	for _, glob := range []string{"templates/*.html", "../approverdevice/templates/*.html"} {
		m, err := filepath.Glob(glob)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range m {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			files++
			for _, tag := range openTags(string(raw)) {
				isCaps := caps.MatchString(tag.attrs)
				if title.MatchString(tag.name) {
					titles++
					if isCaps || tracked.MatchString(tag.attrs) || typed.MatchString(tag.text) {
						t.Errorf("%s:%d: <%s> %q is a section title in capitals; use sentence case", f, tag.line, tag.name, strings.TrimSpace(tag.text))
					}
					continue
				}
				if !isCaps {
					continue
				}
				labels++
				if s := bigger.FindString(tag.attrs); s != "" {
					t.Errorf("%s:%d: <%s> sets capitals at %s; a capitals label is caption size (text-xs)", f, tag.line, tag.name, s)
				}
				if titleBar.MatchString(tag.attrs) && !table.MatchString(tag.name) {
					t.Errorf("%s:%d: <%s> %q titles a card in capitals; use a heading in sentence case", f, tag.line, tag.name, strings.TrimSpace(tag.text))
				}
			}
		}
	}
	t.Logf("examined %d section titles and %d capitals labels in %d templates", titles, labels, files)
	if files < 100 || titles < 300 || labels < 300 {
		t.Errorf("examined only %d titles and %d labels in %d templates; the scan no longer matches the console", titles, labels, files)
	}
}
