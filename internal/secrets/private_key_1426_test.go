package secrets

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	mathrand "math/rand/v2"
	"strings"
	"testing"
	"time"
)

// GitHub #1426: the rule for a private key took its BEGIN line and left the
// key. Every key here is made at run time, so our own scans stay quiet.

const marker1426 = "[REDACTED:private_key_block]"

func pemText(typ string, der []byte, headers map[string]string) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der, Headers: headers}))
}

func randomBytes1426(t testing.TB, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// privateKeys1426 is one key of each kind, as its tool writes it.
func privateKeys1426(t testing.TB) map[string]string {
	t.Helper()
	r, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	e, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalECPrivateKey(e)
	if err != nil {
		t.Fatal(err)
	}
	edDER, err := x509.MarshalPKCS8PrivateKey(ed)
	if err != nil {
		t.Fatal(err)
	}
	body := randomBytes1426(t, 500)
	pgp := strings.TrimSuffix(strings.SplitN(pemText("X", body, nil), "\n", 2)[1], "-----END X-----\n")
	return map[string]string{
		"RSA":       pemText("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(r), nil),
		"EC":        pemText("EC PRIVATE KEY", ecDER, nil),
		"DSA":       pemText("DSA PRIVATE KEY", body, nil),
		"PKCS8":     pemText("PRIVATE KEY", edDER, nil),
		"OpenSSH":   pemText("OPENSSH PRIVATE KEY", append([]byte("openssh-key-v1\x00"), body...), nil),
		"encrypted": pemText("ENCRYPTED PRIVATE KEY", body, nil),
		"old encrypted": pemText("RSA PRIVATE KEY", body, map[string]string{
			"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-128-CBC,00112233445566778899AABBCCDDEEFF"}),
		"PGP": "-----BEGIN PGP " + "PRIVATE KEY BLOCK-----\nVersion: GnuPG v2\nComment: the \"build\" key, C:\\keys\n\n" +
			pgp + "=" + base64.StdEncoding.EncodeToString(body[:3]) + "\n-----END PGP " + "PRIVATE KEY BLOCK-----\n",
	}
}

// strongScan1426 scans without the entropy rule, which would hide a miss.
func strongScan1426(t testing.TB) *MultiDetector {
	t.Helper()
	d, err := NewMultiDetector(Config{EntropyDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func redact1426(d *MultiDetector, in string) string {
	return string(Redact([]byte(in), d.Scan([]byte(in))))
}

func jsonText1426(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func prefixLines1426(s, prefix string) string {
	return prefix + strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\n", "\n"+prefix) + "\n"
}

// TestScan1426_ThePrivateKeyGoesWhole puts each key into each surrounding a
// tool answer or a stored text has, and compares the whole text that is left.
func TestScan1426_ThePrivateKeyGoesWhole(t *testing.T) {
	d := strongScan1426(t)
	for name, key := range privateKeys1426(t) {
		bare := strings.TrimSuffix(key, "\n")
		lines := strings.Split(key, "\n")
		for form, c := range map[string]struct{ in, want string }{
			"lines":     {"before\n" + key + "after\n", "before\n" + marker1426 + "\nafter\n"},
			"CRLF":      {strings.ReplaceAll("before\n"+key+"after\n", "\n", "\r\n"), "before\r\n" + marker1426 + "\r\nafter\r\n"},
			"indented":  {"key: |\n" + prefixLines1426(key, "    ") + "next: 1\n", "key: |\n    " + marker1426 + "\nnext: 1\n"},
			"diff":      {prefixLines1426(key, "+") + "+after\n", "+" + marker1426 + "\n+after\n"},
			"quotation": {prefixLines1426(key, "> ") + "after\n", "> " + marker1426 + "\nafter\n"},
			"numbered":  {"  1\t" + strings.ReplaceAll(bare, "\n", "\n  12\t") + "\n", "  1\t" + marker1426 + "\n"},
		} {
			if got := redact1426(d, c.in); got != c.want {
				t.Errorf("%s, %s: left\n%q\nwant\n%q", name, form, got, c.want)
			}
		}

		// In a JSON string, once and twice encoded, and indented.
		type doc struct {
			Key   string `json:"key"`
			After string `json:"after"`
		}
		in, want := doc{"x " + key + "y", "ordinary"}, doc{"x " + marker1426 + "\ny", "ordinary"}
		once, wantOnce := jsonText1426(t, in), jsonText1426(t, want)
		slashes := strings.ReplaceAll(once, "/", `\/`)
		plus := strings.ReplaceAll(once, "+", `\u002B`)
		for form, c := range map[string]struct{ in, want string }{
			"JSON":                   {once, wantOnce},
			"JSON in JSON":           {jsonText1426(t, once), jsonText1426(t, wantOnce)},
			"JSON, escaped slashes":  {slashes, wantOnce},
			"JSON, escaped plus":     {plus, wantOnce},
			"JSON, CRLF":             {strings.ReplaceAll(once, `\n`, `\r\n`), strings.ReplaceAll(wantOnce, `\n`, `\r\n`)},
			"JSON, indented key":     {jsonText1426(t, "\t"+prefixLines1426(key, "\t")), jsonText1426(t, "\t\t"+marker1426+"\n")},
			"JSON, nothing after it": {jsonText1426(t, []string{bare, "z"}), jsonText1426(t, []string{marker1426, "z"})},
		} {
			got := redact1426(d, c.in)
			if got != c.want {
				t.Errorf("%s, %s: left\n%s\nwant\n%s", name, form, got, c.want)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("%s, %s: the result does not parse", name, form)
			}
		}

		// Cut off: no END line, after a whole line and inside one.
		head := 0
		for i, l := range lines {
			if strings.Contains(l, ":") || l == "" {
				head = i
			}
			if i > 4 {
				break
			}
		}
		if len(lines) > head+5 {
			for form, cut := range map[string]string{
				"cut after a line":  strings.Join(lines[:head+3], "\n"),
				"cut inside a line": strings.Join(lines[:head+3], "\n") + "\n" + lines[head+3][:30],
				"cut in the END":    strings.TrimSuffix(bare, "KEY-----"),
			} {
				if got := redact1426(d, cut); got != marker1426 {
					t.Errorf("%s, %s: left %q", name, form, got)
				}
				j := jsonText1426(t, []string{cut, "ordinary"})
				if got := redact1426(d, j); got != jsonText1426(t, []string{marker1426, "ordinary"}) {
					t.Errorf("%s, %s, JSON: left %s", name, form, got)
				}
			}
		}

		// On one line: the breaks lost, or turned into spaces. Header lines
		// cannot be told apart then.
		if strings.Contains(key, ": ") {
			continue
		}
		for form, sep := range map[string]string{"no breaks": "", "spaces": " "} {
			if got := redact1426(d, "a "+strings.ReplaceAll(bare, "\n", sep)+" b"); got != "a "+marker1426+" b" {
				t.Errorf("%s, %s: left %q", name, form, got)
			}
		}
	}
}

// TestScan1426_PublicTextStays: a public key or a certificate is no secret,
// also when a private key stands between two of them, and a BEGIN line in
// prose or source code takes nothing after it.
func TestScan1426_PublicTextStays(t *testing.T) {
	d := strongScan1426(t)
	key := privateKeys1426(t)["RSA"]
	public := ""
	for _, typ := range []string{"CERTIFICATE", "PUBLIC KEY", "RSA PUBLIC KEY", "CERTIFICATE REQUEST", "PGP PUBLIC KEY BLOCK", "PGP SIGNATURE"} {
		public += pemText(typ, randomBytes1426(t, 300), nil)
	}
	if got := d.Scan([]byte(public)); len(got) != 0 {
		t.Errorf("public blocks gave %d findings, the first of type %s", len(got), got[0].Type)
	}
	if got, want := redact1426(d, public+key+public), public+marker1426+"\n"+public; got != want {
		t.Errorf("a private key between public blocks: left\n%s", got)
	}

	begin, end := "-----BEGIN RSA "+"PRIVATE KEY-----", "-----END RSA "+"PRIVATE KEY-----"
	for _, after := range []string{
		"",
		" starts the file, and the line ends it.",
		"\nThe next line is ordinary text.\n",
		"\nDone\nok\n",
		"\n\ninternal words follow\n",
		"\", \"MIIE\") // the header a test looks for\nfunc next() {}\n",
		"` + body + `" + end,
		"\",\"next\":\"value\"}",
		"\\nordinary\",\"next\":\"value\"}",
		"\nVersion: 2\nName: thing\n",
		"\r\n-----BEGIN CERTIFICATE-----\r\n",
	} {
		in := "x " + begin + after
		if got, want := redact1426(d, in), "x "+marker1426+after; got != want {
			// An END line in the text is a header of its own kind and stays.
			t.Errorf("after a lone BEGIN line: left\n%q\nwant\n%q", got, want)
		}
	}
}

// oldRow1426 is what the version before GitHub #1426 stored for in: its rule for
// the BEGIN line, and today's heuristic rules.
func oldRow1426(t testing.TB, in string) string {
	t.Helper()
	d, err := NewMultiDetector(Config{Patterns: []Pattern{{Name: "private_key_block",
		Regex: `-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----`}}})
	if err != nil {
		t.Fatal(err)
	}
	return redact1426(d, in)
}

// TestScan1426_AnOldRowIsCleaned: a row whose BEGIN line the old version replaced
// loses the rest of the key, a second run finds nothing, and what stands around
// the key stays.
func TestScan1426_AnOldRowIsCleaned(t *testing.T) {
	d := strongScan1426(t)
	for name, key := range privateKeys1426(t) {
		if name == "encrypted" || name == "PGP" {
			continue // the old rule did not know these headers, so the row holds the whole key
		}
		bare := strings.TrimSuffix(key, "\n")
		lines := strings.Split(bare, "\n")
		cut := strings.Join(lines[:len(lines)-1], "\n")
		raw := strings.Replace(bare, lines[0], marker1426, 1)
		rows := map[string][2]string{
			"text":            {oldRow1426(t, "a\n"+key+"after\n"), "a\n" + marker1426 + "\nafter\n"},
			"text, CRLF":      {oldRow1426(t, strings.ReplaceAll("a\n"+key+"after\n", "\n", "\r\n")), "a\r\n" + marker1426 + "\r\nafter\r\n"},
			"JSON":            {oldRow1426(t, jsonText1426(t, []string{key + "after", "z"})), jsonText1426(t, []string{marker1426 + "\nafter", "z"})},
			"JSON in JSON":    {oldRow1426(t, jsonText1426(t, jsonText1426(t, []string{key, "z"}))), jsonText1426(t, jsonText1426(t, []string{marker1426 + "\n", "z"}))},
			"no entropy rule": {"a\n" + raw + "\nafter", "a\n" + marker1426 + "\nafter"},
			"diff":            {prefixLines1426(raw, "+") + "+after", "+" + marker1426 + "\n+after"},
		}
		if !strings.Contains(key, ": ") {
			rows["one line, spaces"] = [2]string{"a " + strings.ReplaceAll(raw, "\n", " ") + " b", "a " + marker1426 + " b"}
			rows["one line"] = [2]string{"a " + strings.ReplaceAll(raw, "\n", "") + " b", "a " + marker1426 + " b"}
		}
		if len(lines) > 6 {
			// Cut off inside the last line, as a size limit does.
			rawCut := strings.Replace(cut[:len(cut)-len(lines[len(lines)-2])-1], lines[0], marker1426, 1)
			rows["cut"] = [2]string{rawCut, marker1426}
			rows["cut, JSON"] = [2]string{jsonText1426(t, []string{rawCut, "z"}), jsonText1426(t, []string{marker1426, "z"})}
		}
		for form, r := range rows {
			got, want := redact1426(d, r[0]), strings.ReplaceAll(r[1], marker1426, "[REDACTED:private_key_remainder]")
			if got != want {
				t.Errorf("%s, %s: the row\n%s\nis cleaned to\n%s\nwant\n%s", name, form, r[0], got, want)
			}
			if again := d.Scan([]byte(got)); len(again) != 0 {
				t.Errorf("%s, %s: a second run finds %d", name, form, len(again))
			}
		}
	}
}

// TestScan1426_AMarkerTakesNothingAfterIt: today's rule leaves the same marker,
// so what follows a removed key, or a marker in prose, is not a key.
func TestScan1426_AMarkerTakesNothingAfterIt(t *testing.T) {
	d := strongScan1426(t)
	key := privateKeys1426(t)["RSA"]
	hash := strings.Repeat("0a1b2c3d", 8)
	for _, after := range []string{
		"", " is the marker a reader sees.", "\nThe next line is ordinary text.\n", "\nresponsibilities_and_internationalization\n",
		"\n/usr/share/internationalization/messages/en/LC/messages/file\n", "\n" + hash + "\n", "\n" + hash + "  key.pem\n" + hash + "  b.pem\n",
		"\n[REDACTED:entropy]\n", "\n[REDACTED:entropy]\n[REDACTED:entropy]\n", "\n" + marker1426 + "\n",
		"\nComment: ordinary\n", "\n" + pemText("CERTIFICATE", randomBytes1426(t, 300), nil), "\",\"" + hash + "\",\"" + hash + "\"",
	} {
		if got := d.Scan([]byte("x " + marker1426 + after)); len(got) != 0 {
			t.Errorf("after a marker %q was taken", got[0].Match)
		}
		want := "x " + marker1426 + "\n" + after
		once := redact1426(d, "x "+key+after)
		if once != want || redact1426(d, once) != once {
			t.Errorf("after a key: %q, and a second run %q", once, redact1426(d, once))
		}
	}
}

// TestScan1426_JSONStaysJSON pins the invariant at Redact for this rule: any
// mix of key pieces and awkward characters, encoded once or twice, still
// parses after redaction, and the string beside it is untouched.
func TestScan1426_JSONStaysJSON(t *testing.T) {
	d := strongScan1426(t)
	keys := privateKeys1426(t)
	pieces := []string{"\n", "\r\n", "\t", " ", "\"", "\\", "\\n", "/", "-", "+", "é", "u002b", "12:", "Comment: a\"b\\", "DEK-Info: x",
		"-----BEGIN PRIVATE " + "KEY-----", "-----END PRIVATE " + "KEY-----", marker1426, "[REDACTED:entropy]", strings.Repeat("Ab3/", 8), "word"}
	for _, k := range keys {
		pieces = append(pieces, k, strings.SplitAfter(k, "\n")[0])
	}
	rnd := mathrand.New(mathrand.NewPCG(14, 26))
	hits := 0
	for range 4000 {
		var b strings.Builder
		for range 1 + rnd.IntN(9) {
			b.WriteString(pieces[rnd.IntN(len(pieces))])
		}
		in := jsonText1426(t, []string{b.String(), "beside"})
		if rnd.IntN(2) == 0 {
			in = jsonText1426(t, []string{in, "beside"})
		}
		out := redact1426(d, in)
		var got []string
		if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 2 || got[1] != "beside" {
			t.Fatalf("redaction broke the JSON (%v):\nin  %s\nout %s", err, in, out)
		}
		if out != in {
			hits++
		}
	}
	if hits < 1000 {
		t.Errorf("only %d of 4000 texts held a finding; the test proves little", hits)
	}
}

// TestScan1426_HostileTextIsReadOnce: header values that hold BEGIN lines must
// not make the scan read the rest of the text again from each of them. A text 16
// times as long then takes about 16 times as long; read again from every line, it
// takes about 256 times. A limit in seconds failed in CI on 2026-12-26: the race
// detector with coverage makes this scan 20 times slower.
func TestScan1426_HostileTextIsReadOnce(t *testing.T) {
	d, err := NewMultiDetector(Config{EntropyDisabled: true, Patterns: onlyPrivateKey1426()})
	if err != nil {
		t.Fatal(err)
	}
	// The best of three, so that another program on the machine does not count.
	scan := func(line string, size int) time.Duration {
		text := []byte(strings.Repeat(line, size/len(line)))
		best := time.Hour
		for range 3 {
			start := time.Now()
			if len(d.Scan(text)) == 0 {
				t.Fatalf("no finding in %d bytes", size)
			}
			best = min(best, time.Since(start))
		}
		return best
	}
	for _, br := range []string{"\n", `\n`, marker1426 + "\n", marker1426 + `\n`} {
		line := "-----BEGIN PRIVATE " + "KEY-----" + br + "Comment: "
		if after, old := strings.CutPrefix(br, marker1426); old {
			br = after
			line = marker1426 + br + "Comment: a" + strings.Repeat(br+strings.Repeat("Ab3/", 16), 2) + br + "Comment: "
		}
		small, large := scan(line, 4<<10), scan(line, 64<<10)
		if large > 64*small {
			t.Errorf("break %q: 4 KiB in %s, 64 KiB in %s", br, small, large)
		}
	}
}

// BenchmarkScan1426 measures the rule alone on 1 MiB: a text without a key,
// one key at its end, and the worst case, BEGIN lines throughout.
func BenchmarkScan1426(b *testing.B) {
	d, err := NewMultiDetector(Config{EntropyDisabled: true, Patterns: onlyPrivateKey1426()})
	if err != nil {
		b.Fatal(err)
	}
	key := privateKeys1426(b)["RSA"]
	fill := func(s string) string { return strings.Repeat(s, 1<<20/len(s)) }
	prose := fill(`{"id":"A-17","text":"The nightly job copied 214 files - none failed - in 3.2 s."},` + "\n")
	for name, text := range map[string]string{
		"no key":          prose,
		"one key":         prose + key,
		"keys only":       fill(key),
		"markers":         fill(marker1426 + "\n"),
		"BEGIN lines":     fill(strings.SplitAfter(key, "\n")[0]),
		"a long open key": strings.Split(key, "\n")[0] + "\n" + fill(strings.SplitAfter(key, "\n")[2]) + "!",
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			for i := 0; i < b.N; i++ {
				d.Scan([]byte(text))
			}
		})
	}
}

func onlyPrivateKey1426() []Pattern {
	var out []Pattern
	for _, p := range DefaultPatterns() {
		if strings.HasPrefix(p.Name, "private_key_") {
			out = append(out, p)
		}
	}
	return out
}
