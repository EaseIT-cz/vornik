package secrets

// GitHub #1451: `vornikctl secrets scan-history` read 1.36 MB/s on the rows
// below, because every rule ran over every byte. Scan now skips a rule whose
// literals a text does not hold. These tests hold the new Scan against the old
// one: which findings a text gives must not change.

import (
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"
	"testing"
)

// madeUpRows1451 builds stored-looking rows (GitHub #1451): JSON tool calls,
// prose, logs and source code, without a credential in them. Fixed seed.
func madeUpRows1451(n, size int) [][]byte {
	r := rand.New(rand.NewSource(1451))
	words := strings.Fields("the task reads a file and writes the result to disk while status running completed author token budget step agent output path internal config workflow password reset asks secret santa authority aws region sketch task-list risk")
	rows := make([][]byte, n)
	for i := range rows {
		var b strings.Builder
		for b.Len() < size {
			switch r.Intn(5) {
			case 0:
				fmt.Fprintf(&b, `{"path":"/srv/work/%s/%s.go","line":%d,"ok":true,"id":"%08x-%04x-4000-8000-%012x"},`, words[r.Intn(len(words))], words[r.Intn(len(words))], r.Intn(5000), r.Uint32(), r.Intn(65536), r.Int63n(1<<47))
			case 1:
				fmt.Fprintf(&b, "2026-12-26T10:%02d:%02dZ INFO step=%d status=done\\n", r.Intn(60), r.Intn(60), r.Intn(99))
			case 2:
				fmt.Fprintf(&b, "func %s(ctx context.Context, n int) error {\n\treturn fmt.Errorf(\"%s: %%w\", err)\n}\n", words[r.Intn(len(words))], words[r.Intn(len(words))])
			case 3:
				fmt.Fprintf(&b, "see https://docs.example.test/%s/%s?page=%d for more. ", words[r.Intn(len(words))], words[r.Intn(len(words))], r.Intn(50))
			default:
				for range 12 {
					b.WriteString(words[r.Intn(len(words))])
					b.WriteByte(' ')
				}
			}
		}
		rows[i] = []byte(b.String())
	}
	return rows
}

func BenchmarkScan1451(b *testing.B) {
	d, err := NewMultiDetector(Config{})
	if err != nil {
		b.Fatal(err)
	}
	for _, size := range []int{900, 12600} {
		rows := madeUpRows1451(64, size)
		b.Run(fmt.Sprintf("bytes=%d", size), func(b *testing.B) {
			total := 0
			for _, r := range rows {
				total += len(r)
			}
			b.SetBytes(int64(total / len(rows)))
			for i := 0; i < b.N; i++ {
				d.Scan(rows[i%len(rows)])
			}
		})
	}
}

// oldScan1451 is Scan as it was before GitHub #1451, copied from commit
// 73cfb8a5b: every rule over every text, the entropy candidates by expression.
func oldScan1451(d *MultiDetector, text []byte) []Finding {
	if d == nil || len(text) < 16 {
		return nil
	}
	var findings []Finding
	for _, p := range d.patterns {
		for _, m := range p.re.FindAllIndex(text, -1) {
			start, end := m[0], m[1]
			if p.name == "generic_kv" {
				if sub := p.re.FindSubmatchIndex(text[start:end]); len(sub) >= 4 && sub[2] >= 0 {
					start, end = start+sub[2], start+sub[3]
				}
			}
			findings = append(findings, Finding{Type: p.name, Match: string(text[start:end]), Start: start, End: end})
		}
	}
	if d.entropyEnabled {
		entropyTokenRe := regexp.MustCompile(`[A-Za-z0-9+/=_\-]{` + fmt.Sprintf("%d", d.entropyMinLen) + `,}`)
		regexSpans := spanIndex(findings)
		documentSpans := googleDocumentURLSpans(text)
		for _, m := range entropyTokenRe.FindAllIndex(text, -1) {
			start, end := m[0], m[1]
			if regexSpans.overlaps(start, end) || withinGoogleDocumentURL(documentSpans, start, end) {
				continue
			}
			tok := text[start:end]
			if shannonEntropy(tok) < d.entropyMinBits {
				continue
			}
			findings = append(findings, Finding{Type: "entropy", Match: string(tok), Start: start, End: end})
		}
	}
	if len(d.allowlist) > 0 && len(findings) > 0 {
		filtered := findings[:0]
		for _, f := range findings {
			match := text[f.Start:f.End]
			suppressed := d.allowed(match)
			if !allowlistEligible(f) {
				suppressed = d.allowedWhole(match)
			}
			if suppressed {
				continue
			}
			filtered = append(filtered, f)
		}
		findings = filtered
	}
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Start != findings[j].Start {
			return findings[i].Start < findings[j].Start
		}
		return findings[i].End > findings[j].End
	})
	if len(findings) > 1 {
		dedup := findings[:1]
		for i := 1; i < len(findings); i++ {
			prev := dedup[len(dedup)-1]
			if findings[i].Start == prev.Start && findings[i].End == prev.End {
				continue
			}
			dedup = append(dedup, findings[i])
		}
		findings = dedup
	}
	return findings
}

// operatorRules1451 are shapes an operator may write; most have no literal, or
// one that is hard to derive.
var operatorRules1451 = []Pattern{
	{Name: "c_optional", Regex: `(?:corp-)?[0-9]{9}x`},
	{Name: "c_star", Regex: `(?:key)*[QZ]{6}`},
	{Name: "c_branches", Regex: `(?:tok_[a-z]{12}|[0-9]{4}(?:-[0-9]{4}){3})`},
	{Name: "c_fold", Regex: `(?i)desk-?key[0-9]{8}`},
	{Name: "c_part_fold", Regex: `Task(?i:ok)=[a-f]{10}`},
	{Name: "c_class", Regex: `[kK][sS]_[0-9a-f]{10}`},
	{Name: "c_unicode", Regex: `klíč=[a-z]{10}`},
	{Name: "c_lines", Regex: `(?m)^pin [0-9]{12}$`},
	{Name: "c_repeat", Regex: `(?:ab){2,3}#[0-9]{8}`},
	{Name: "c_nested", Regex: `((x|y)z(1|2)|w)_[0-9]{10}`},
	{Name: "c_empty_branch", Regex: `(?:pre|)[0-9]{14}Z`},
	{Name: "c_short", Regex: `#[0-9]{15}`},
}

// writeMatch1451 writes a random string that re matches, word boundaries aside.
// A case-insensitive letter is written in any of its cases, U+017F and U+212A
// included.
func writeMatch1451(r *rand.Rand, b *strings.Builder, re *syntax.Regexp) {
	switch re.Op {
	case syntax.OpLiteral:
		for _, c := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 {
				for range r.Intn(4) {
					c = foldNext1451(c)
				}
			}
			b.WriteRune(c)
		}
	case syntax.OpCharClass:
		i := r.Intn(len(re.Rune)/2) * 2
		lo, hi := re.Rune[i], min(re.Rune[i+1], re.Rune[i]+200)
		b.WriteRune(lo + rune(r.Intn(int(hi-lo)+1)))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		b.WriteRune(rune('!' + r.Intn(90)))
	case syntax.OpCapture:
		writeMatch1451(r, b, re.Sub[0])
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			writeMatch1451(r, b, sub)
		}
	case syntax.OpAlternate:
		writeMatch1451(r, b, re.Sub[r.Intn(len(re.Sub))])
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		low, high := re.Min, re.Max
		switch re.Op {
		case syntax.OpStar:
			low, high = 0, 3
		case syntax.OpPlus:
			low, high = 1, 4
		case syntax.OpQuest:
			low, high = 0, 1
		}
		if high < 0 || high > low+6 {
			high = low + 6
		}
		for range low + r.Intn(high-low+1) {
			writeMatch1451(r, b, re.Sub[0])
		}
	}
}

func foldNext1451(c rune) rune {
	for _, orbit := range [][]rune{{'k', 'K', '\u212a'}, {'s', 'S', '\u017f'}} {
		for i, o := range orbit {
			if o == c {
				return orbit[(i+1)%3]
			}
		}
	}
	switch {
	case 'a' <= c && c <= 'z':
		return c - 32
	case 'A' <= c && c <= 'Z':
		return c + 32
	}
	return c
}

// TestScanSkipsNoRuleThatMatches1451 is the differential test: the old Scan and
// the new one over texts built from every rule's own expression, whole and
// damaged, in rows with and without other text.
func TestScanSkipsNoRuleThatMatches1451(t *testing.T) {
	rules := append(DefaultPatterns(), operatorRules1451...)
	rows := madeUpRows1451(40, 400)
	r := rand.New(rand.NewSource(1))
	configs := map[string]Config{
		"defaults":                 {Patterns: rules},
		"no allowlist to speak of": {Patterns: rules, Allowlist: []string{`never-in-a-text`}},
		"short entropy runs":       {Patterns: rules, EntropyMinLen: 20, EntropyMinBits: 3},
	}
	for name, cfg := range configs {
		d, err := NewMultiDetector(cfg)
		if err != nil {
			t.Fatal(err)
		}
		hits, texts := map[string]int{}, 0
		for _, p := range rules {
			re, err := syntax.Parse(p.Regex, syntax.Perl)
			if err != nil {
				t.Fatal(err)
			}
			for i := range 300 {
				var b strings.Builder
				writeMatch1451(r, &b, re)
				secret := b.String()
				if i%3 == 1 { // damaged: one byte changed, any byte
					raw := []byte(secret)
					raw[r.Intn(len(raw))] = byte(r.Intn(256))
					secret = string(raw)
				}
				text := []string{"", "x", "\n", " "}[r.Intn(4)] + secret + []string{"", "x", "\n", ` "`}[r.Intn(4)]
				if i%2 == 0 {
					row := string(rows[r.Intn(len(rows))])
					cut := r.Intn(len(row))
					text = row[:cut] + text + row[cut:]
				}
				want, got := oldScan1451(d, []byte(text)), d.Scan([]byte(text))
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s, rule %s, text %q:\n got %v\nwant %v", name, p.Name, text, got, want)
				}
				texts++
				for _, f := range want {
					hits[f.Type]++
				}
			}
		}
		// The denominator: a rule that never fired was not compared.
		for _, p := range rules {
			if hits[p.Name] < 10 {
				t.Errorf("%s: rule %s fired %d times in %d texts; too few to compare", name, p.Name, hits[p.Name], texts)
			}
		}
		if hits[FindingTypeEntropy] < 20 {
			t.Errorf("%s: entropy fired %d times", name, hits[FindingTypeEntropy])
		}
	}
}

// TestNeedlesOf1451 names what is derived: every shipped rule has a needle, and
// an expression that can match without a literal has none.
func TestNeedlesOf1451(t *testing.T) {
	for _, p := range DefaultPatterns() {
		if len(needlesOf(p.Regex)) == 0 {
			t.Errorf("%s has no needle: it runs over every byte", p.Name)
		}
	}
	for expr, want := range map[string]string{
		`\bsk-[a-z]{9}`:           "sk-",
		`(?i)AWS.{0,9}(?:id|key)`: "aws",
		`g(?:h|l)[px]_[0-9]+`:     "ghp_ ghx_ glp_ glx_",
		`(?:one|two[0-9]+)`:       "one two",
		`(?:one|[0-9]+)`:          "",
		`(?:one)?[0-9]+`:          "",
		`(?:one)*[0-9]+`:          "",
		`(?:one){0,2}[0-9]+`:      "",
		`(?:one)+[0-9]+`:          "one",
		`#[0-9]+`:                 "",
		`klíč[0-9]+`:              "",
	} {
		var got []string
		for _, n := range needlesOf(expr) {
			got = append(got, string(n))
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: needles %q, want %q", expr, got, want)
		}
	}
}
